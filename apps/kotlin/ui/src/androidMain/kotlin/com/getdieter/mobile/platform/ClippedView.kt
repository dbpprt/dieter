package com.getdieter.mobile.platform

import android.view.View
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.widget.FrameLayout

/**
 * Keeps a web view inside its place: Compose does not clip embedded views, so a web view paints its
 * background over its neighbours. A parent view clips it and skips it while it is off screen. A
 * Compose clip would leave an empty clip there, on which Android's renderer crashes.
 */
internal class ClippedView<T : View>(val content: T) : FrameLayout(content.context) {
    init {
        // Wrapping its content, a web view gives pages a height of zero.
        addView(content, LayoutParams(MATCH_PARENT, MATCH_PARENT))
    }
}
