package com.getdieter.core.artifacts

import com.getdieter.api.v1.ContentPresentation
import com.getdieter.api.v1.Conversation
import com.getdieter.api.v1.FileDocument
import com.getdieter.core.composition.Attachments
import com.getdieter.core.files.CodeLanguage
import com.getdieter.core.files.FilePaths
import com.getdieter.core.files.codeLanguageForPath
import com.getdieter.core.identity.Hosts
import com.getdieter.core.presentation.ByteSizes
import com.getdieter.core.presentation.TimelineItem
import com.getdieter.core.runtime.Timestamps

/** What a result is, for its icon, label and viewer. */
enum class ArtifactKind {
    MARKDOWN,
    CODE,
    TEXT,
    HTML,
    IMAGE,
    SVG,
    PDF,
    LINK,

    /** Another binary file; it can only be shared or saved. */
    FILE,
}

/** One version of a result: consecutive presentations of the same content. */
data class ArtifactVersion(val number: Int, val presentations: List<ContentPresentation>) {
    /** The presentation that describes the version; a repeated one may add a title or a line. */
    val latest: ContentPresentation
        get() = presentations.last()
}

/** A file or URL an agent presented, with every version it presented; oldest first. */
data class Artifact(val id: String, val versions: List<ArtifactVersion>) {
    val latest: ArtifactVersion
        get() = versions.last()

    val path: String
        get() = latest.latest.path

    val url: String
        get() = latest.latest.url

    val kind: ArtifactKind
        get() = Artifacts.kind(latest.latest)

    val title: String
        get() = Artifacts.title(latest.latest)

    /** The version [number]; null when it is not kept in the conversation any more. */
    fun version(number: Int): ArtifactVersion? = versions.firstOrNull { it.number == number }
}

/** [artifact] as one transcript row presented it. */
data class ArtifactRef(val artifact: Artifact, val version: ArtifactVersion) {
    val superseded: Boolean
        get() = version.number < artifact.latest.number
}

/** Transcript positions of results: by timeline row ID, and those before the first row. */
data class ArtifactPlacements(
    val byRow: Map<String, List<ArtifactRef>> = emptyMap(),
    val leading: List<ArtifactRef> = emptyList(),
)

/** The results of a conversation: what they are, their versions, and where they appear. */
object Artifacts {
    /**
     * The presentations of [conversation]. A daemon without the history reports only the latest
     * one, without the message it belongs to.
     */
    fun presentations(conversation: Conversation?): List<ContentPresentation> =
        conversation?.presentations.orEmpty().ifEmpty {
            listOfNotNull(conversation?.presented_content)
        }

    /** [presentations] (oldest first) by file or URL, the most recently presented first. */
    fun of(presentations: List<ContentPresentation>): List<Artifact> {
        val grouped = LinkedHashMap<String, MutableList<ContentPresentation>>()
        for (presentation in presentations) {
            val id = id(presentation) ?: continue
            // Re-inserting keeps the map in order of the latest presentation.
            val held = grouped.remove(id) ?: mutableListOf()
            held += presentation
            grouped[id] = held
        }
        return grouped.map { (id, held) -> Artifact(id, versions(held)) }.reversed()
    }

    /** The results each message presented, by message ID; "" for those before any message. */
    fun byMessage(artifacts: List<Artifact>): Map<String, List<ArtifactRef>> {
        val refs = LinkedHashMap<String, MutableList<Pair<ContentPresentation, ArtifactRef>>>()
        for (artifact in artifacts) for (version in artifact.versions) for (presentation in
            version.presentations) {
            val row = refs.getOrPut(presentation.message_id) { mutableListOf() }
            // One card per result and message: the last version it presented there.
            row.removeAll { it.second.artifact.id == artifact.id }
            row += presentation to ArtifactRef(artifact, version)
        }
        return refs.mapValues { (_, row) ->
            row.sortedWith { a, b -> Timestamps.compare(a.first.created_at, b.first.created_at) }
                .map { it.second }
        }
    }

    /**
     * Where [artifacts] show in a transcript of [messageIds] (loaded, in order): after the row that
     * covers their message, else after the nearest row before it. A message that is not loaded has
     * none.
     */
    fun placements(
        artifacts: List<Artifact>,
        messageIds: List<String>,
        rows: List<TimelineItem>,
    ): ArtifactPlacements {
        if (artifacts.isEmpty()) return ArtifactPlacements()
        val refs = byMessage(artifacts)
        val rowOf = HashMap<String, String>()
        for (row in rows) for (id in row.messageIds) rowOf[id] = row.id
        val placed = LinkedHashMap<String, List<ArtifactRef>>()
        val leading = refs[""].orEmpty().toMutableList()
        var current: String? = null
        for (id in messageIds) {
            current = rowOf[id] ?: current
            val shown = refs[id]?.takeIf { id.isNotEmpty() } ?: continue
            val row = current
            if (row == null) leading += shown
            else {
                // One card per result and row, for the last version the row presented.
                val again = shown.mapTo(HashSet()) { it.artifact.id }
                placed[row] = placed[row].orEmpty().filterNot { it.artifact.id in again } + shown
            }
        }
        return ArtifactPlacements(placed, leading)
    }

    /**
     * The type [document] leaves Dieter with: other apps are offered by it, so it is never empty.
     */
    fun mimeType(document: FileDocument): String =
        Attachments.mediaType(document.mime_type, document.name).let {
            if (it == Attachments.OCTET_STREAM && !document.binary) "text/plain" else it
        }

    private fun id(presentation: ContentPresentation): String? =
        when {
            presentation.path.isNotEmpty() -> "file:${presentation.path}"
            presentation.url.isNotEmpty() -> "url:${presentation.url}"
            else -> null
        }

    private fun versions(presentations: List<ContentPresentation>): List<ArtifactVersion> {
        val versions = mutableListOf<ArtifactVersion>()
        for (presentation in presentations) {
            val last = versions.lastOrNull()
            if (last != null && last.latest.revision == presentation.revision)
                versions[versions.lastIndex] =
                    last.copy(presentations = last.presentations + presentation)
            else versions += ArtifactVersion(versions.size + 1, listOf(presentation))
        }
        return versions
    }

    fun kind(presentation: ContentPresentation): ArtifactKind =
        if (presentation.url.isNotEmpty()) ArtifactKind.LINK
        else kind(presentation.path, presentation.mime_type, binary = null)

    /**
     * What the file at [path] is. [binary] is whether its content is; null before it was read, when
     * the media type decides.
     */
    fun kind(path: String, mimeType: String, binary: Boolean?): ArtifactKind {
        val name = path.substringAfterLast('/')
        val mime = mimeType.substringBefore(';').trim().lowercase()
        val language = codeLanguageForPath(name)
        val opaque =
            binary
                ?: (mime.isNotEmpty() &&
                    !mime.startsWith("text/") &&
                    mime !in textTypes &&
                    language == CodeLanguage.PLAIN_TEXT)
        if (binary != true) {
            if (extension(name) == "svg") return ArtifactKind.SVG
            if (extension(name) in webPages) return ArtifactKind.HTML
        }
        return when (FilePaths.renderer(name, mime, opaque)) {
            FilePaths.Renderer.PDF -> ArtifactKind.PDF
            FilePaths.Renderer.IMAGE -> ArtifactKind.IMAGE
            FilePaths.Renderer.UNSUPPORTED -> ArtifactKind.FILE
            FilePaths.Renderer.MARKDOWN -> ArtifactKind.MARKDOWN
            FilePaths.Renderer.TEXT ->
                if (language == CodeLanguage.PLAIN_TEXT) ArtifactKind.TEXT else ArtifactKind.CODE
        }
    }

    fun title(presentation: ContentPresentation): String =
        presentation.title.ifBlank {
            if (presentation.url.isNotEmpty()) host(presentation.url) else name(presentation)
        }

    fun kindLabel(kind: ArtifactKind, path: String): String =
        when (kind) {
            ArtifactKind.MARKDOWN -> "Markdown"
            ArtifactKind.CODE -> codeLanguageForPath(path).displayName
            ArtifactKind.TEXT -> "Text"
            ArtifactKind.HTML -> "Web page"
            ArtifactKind.IMAGE -> "Image"
            ArtifactKind.SVG -> "SVG image"
            ArtifactKind.PDF -> "PDF"
            ArtifactKind.LINK -> "Link"
            ArtifactKind.FILE ->
                extension(path.substringAfterLast('/'))
                    .takeIf { it.length in 1..MAX_EXTENSION }
                    ?.let { "${it.uppercase()} file" } ?: "File"
        }

    /** "4.2 KB"; empty when the presentation does not say. */
    fun sizeLabel(presentation: ContentPresentation): String =
        if (presentation.revision.isEmpty()) "" else ByteSizes.format(presentation.size)

    /** "report.md · Markdown · 4.2 KB"; the file name only when the title is another. */
    fun subtitle(presentation: ContentPresentation): String =
        if (presentation.url.isNotEmpty())
            listOf(
                    host(presentation.url).takeIf { it != title(presentation) },
                    if (machineOnly(presentation.url)) "Runs on its machine" else "Link",
                )
                .joined()
        else
            listOf(
                    name(presentation).takeIf { it != title(presentation) },
                    kindLabel(kind(presentation), presentation.path),
                    sizeLabel(presentation),
                )
                .joined()

    /** The result list's second line, e.g. "Markdown · 4.2 KB · 3 versions". */
    fun listSubtitle(artifact: Artifact): String =
        listOf(
                subtitle(artifact.latest.latest),
                artifact.versions.size.takeIf { it > 1 }?.let { "$it versions" },
            )
            .joined()

    /** "Version 2"; empty while there is only one. */
    fun versionLabel(ref: ArtifactRef): String =
        if (ref.artifact.versions.size > 1) "Version ${ref.version.number}" else ""

    fun accessibilityLabel(ref: ArtifactRef): String =
        listOf(
                "Result: ${title(ref.version.latest)}",
                subtitle(ref.version.latest).replace(" · ", ", "),
                versionLabel(ref),
                if (ref.superseded) "a newer version is available" else "",
            )
            .filter { it.isNotEmpty() }
            .joinToString(", ")

    /** A loopback URL: it names the machine that presented it, not this device. */
    fun machineOnly(url: String): Boolean {
        val host = authority(url)
        val name =
            if (host.startsWith("[")) host.substringBefore(']') + "]" else host.substringBefore(':')
        return Hosts.isLoopback(name) || name == "0.0.0.0" || name.endsWith(".localhost")
    }

    /** The host with an explicit port, as a person names the page. */
    fun host(url: String): String = authority(url).removePrefix("www.").ifEmpty { url }

    private fun authority(url: String): String =
        url.substringAfter("://", "")
            .takeWhile { it != '/' && it != '?' && it != '#' }
            .substringAfterLast('@')
            .lowercase()

    private fun name(presentation: ContentPresentation) = presentation.path.substringAfterLast('/')

    private fun extension(name: String) = name.substringAfterLast('.', "").lowercase()

    private fun List<String?>.joined() = filterNot { it.isNullOrEmpty() }.joinToString(" · ")

    private const val MAX_EXTENSION = 5
    private val webPages = setOf("html", "htm", "xhtml")
    private val textTypes =
        setOf(
            "application/json",
            "application/xml",
            "application/javascript",
            "application/x-sh",
            "application/yaml",
            "application/toml",
            "application/sql",
        )
}
