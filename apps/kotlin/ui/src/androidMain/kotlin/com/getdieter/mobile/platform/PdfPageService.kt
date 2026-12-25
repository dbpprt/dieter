package com.getdieter.mobile.platform

import android.app.Service
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.pdf.PdfRenderer
import android.os.Binder
import android.os.Build
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import java.io.File
import kotlin.math.sqrt
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okio.ByteString

private const val OPEN = IBinder.FIRST_CALL_TRANSACTION
private const val RENDER = IBinder.FIRST_CALL_TRANSACTION + 1
private const val DONE = 0
private const val LOCKED = 1
private const val UNREADABLE = 2
private const val MAX_PAGES = 1_000
private const val MAX_PIXELS = 12_000_000.0

/**
 * Draws the pages of an untrusted PDF. Android runs it as an isolated process: no network, no files
 * and no permissions of Dieter, so a PDF that breaks the parser breaks nothing else.
 */
class PdfPageService : Service() {
    private val open = mutableListOf<PdfPages>()

    /** Each document binds with an intent of its own, so each has its own pages. */
    override fun onBind(intent: Intent): IBinder = PdfPages().also { open += it }

    override fun onDestroy() = open.forEach { it.close() }
}

private class PdfPages : Binder() {
    private var renderer: PdfRenderer? = null

    @Synchronized
    override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
        if (reply == null || (code != OPEN && code != RENDER))
            return super.onTransact(code, data, reply, flags)
        try {
            if (code == OPEN) open(data, reply) else render(data, reply)
        } catch (_: SecurityException) {
            reply.answer(LOCKED)
        } catch (_: Exception) {
            reply.answer(UNREADABLE)
        }
        return true
    }

    private fun open(data: Parcel, reply: Parcel) {
        val file = checkNotNull(ParcelFileDescriptor.CREATOR.createFromParcel(data))
        val pdf = PdfRenderer(file).also { renderer = it }
        val pages = minOf(pdf.pageCount, MAX_PAGES)
        val sizes = IntArray(pages * 2)
        for (index in 0 until pages) pdf.openPage(index).use {
            sizes[index * 2] = it.width
            sizes[index * 2 + 1] = it.height
        }
        reply.answer(DONE)
        reply.writeIntArray(sizes)
    }

    private fun render(data: Parcel, reply: Parcel) {
        val index = data.readInt()
        val wanted = data.readInt()
        checkNotNull(renderer).openPage(index).use { page ->
            val ratio = page.height.toDouble() / page.width
            val width = minOf(wanted.toDouble(), sqrt(MAX_PIXELS / ratio)).toInt().coerceAtLeast(1)
            val height = (width * ratio).toInt().coerceAtLeast(1)
            val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
            bitmap.eraseColor(Color.WHITE)
            page.render(bitmap, null, null, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
            val text =
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.VANILLA_ICE_CREAM) ""
                else page.textContents.joinToString("\n") { it.text }.take(4_000)
            reply.answer(DONE)
            reply.writeString(text)
            bitmap.writeToParcel(reply, 0)
            bitmap.recycle()
        }
    }

    private fun Parcel.answer(status: Int) {
        setDataSize(0)
        setDataPosition(0)
        writeInt(status)
    }

    @Synchronized
    fun close() {
        renderer?.close()
        renderer = null
    }
}

internal class PdfPageSize(val width: Int, val height: Int)

/** A drawn page and what it says (Android 15+), for screen readers. */
internal class PdfPage(val bitmap: Bitmap, val text: String)

/** One PDF open in [PdfPageService]. */
internal class PdfDocument(private val context: Context) {
    private val service = CompletableDeferred<IBinder>()
    private val turn = Mutex()
    private var bound = false
    private val connection =
        object : ServiceConnection {
            override fun onServiceConnected(name: ComponentName, binder: IBinder) {
                service.complete(binder)
            }

            override fun onServiceDisconnected(name: ComponentName) = Unit
        }

    suspend fun open(bytes: ByteString): List<PdfPageSize> {
        bound =
            context.bindService(
                // Only intents of different types get binders of their own.
                Intent(context, PdfPageService::class.java)
                    .setType("application/x-${java.util.UUID.randomUUID()}"),
                connection,
                Context.BIND_AUTO_CREATE,
            )
        check(bound) { "Dieter could not start the PDF viewer." }
        val file =
            withContext(Dispatchers.IO) {
                val copy = File.createTempFile("result", ".pdf", context.cacheDir)
                try {
                    copy.outputStream().use { bytes.write(it) }
                    ParcelFileDescriptor.open(copy, ParcelFileDescriptor.MODE_READ_ONLY)
                } finally {
                    // The descriptor keeps the content; nothing stays on disk.
                    copy.delete()
                }
            }
        return file.use {
            call(OPEN, { data -> it.writeToParcel(data, 0) }) { reply ->
                val sizes = reply.createIntArray() ?: IntArray(0)
                List(sizes.size / 2) { PdfPageSize(sizes[it * 2], sizes[it * 2 + 1]) }
            }
        }
    }

    suspend fun page(index: Int, width: Int): PdfPage =
        call(
            RENDER,
            {
                it.writeInt(index)
                it.writeInt(width)
            },
        ) { reply ->
            val text = reply.readString().orEmpty()
            PdfPage(Bitmap.CREATOR.createFromParcel(reply), text)
        }

    private suspend fun <T> call(code: Int, write: (Parcel) -> Unit, read: (Parcel) -> T): T {
        val binder = withTimeout(10_000) { service.await() }
        // Pages scrolled past while waiting are cancelled before they are drawn.
        return turn.withLock {
            withContext(Dispatchers.IO) {
                val data = Parcel.obtain()
                val reply = Parcel.obtain()
                try {
                    write(data)
                    binder.transact(code, data, reply, 0)
                    when (reply.readInt()) {
                        DONE -> read(reply)
                        LOCKED -> error("This PDF needs a password, which the preview cannot take.")
                        else -> error("Dieter cannot read this PDF.")
                    }
                } finally {
                    data.recycle()
                    reply.recycle()
                }
            }
        }
    }

    fun close() {
        if (bound) context.unbindService(connection)
        bound = false
    }
}
