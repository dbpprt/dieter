package com.getdieter.core.artifacts

import okio.ByteString

/**
 * How an untrusted web page or SVG an agent presented is shown: as a still picture of itself. The
 * platform's web view adds its own locks (scripts off, network off, navigation cancelled); these
 * rules hold even where one of those is missing.
 */
object ArtifactPages {
    /** The page's own origin on Android. Nothing is served there but the page. */
    const val ORIGIN = "https://artifact.dieter.invalid/"

    /** Inline styles and embedded (`data:`) images and fonts; nothing else loads or runs. */
    const val POLICY =
        "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; " +
            "form-action 'none'; base-uri 'none'"

    /**
     * Response headers for the page. `sandbox` also takes its origin, forms and downloads; a link
     * may still ask for a new window, so that tapping it is noticed. The prefetch header keeps link
     * targets from being looked up.
     */
    val HEADERS: Map<String, String> =
        mapOf(
            "Content-Security-Policy" to "$POLICY; sandbox allow-popups",
            "X-Content-Type-Options" to "nosniff",
            "X-DNS-Prefetch-Control" to "off",
            "Referrer-Policy" to "no-referrer",
            "Cache-Control" to "no-store",
        )

    // `<link>` can open connections (preconnect, dns-prefetch) that no policy covers, a frame's
    // srcdoc could hide one in entities, and `<base>` would move relative links. None of them has a
    // use here: what they load is blocked anyway. Tag names cannot be obfuscated in HTML.
    private val inertTags =
        Regex("<(/?)(link|iframe|frame|frameset|object|embed|portal|base)", RegexOption.IGNORE_CASE)
    private val doctype = Regex("^\\s*<!doctype[^>]*>", RegexOption.IGNORE_CASE)

    /** [html] with the policy in front of everything it contains. */
    fun page(html: String): String {
        val source = html.removePrefix("\uFEFF")
        val declared = doctype.find(source)?.value.orEmpty()
        val body = source.substring(declared.length).replace(inertTags, "<$1x-$2")
        return declared.trim() +
            "<meta charset=\"utf-8\">" +
            "<meta http-equiv=\"Content-Security-Policy\" content=\"$POLICY\">" +
            "<meta http-equiv=\"x-dns-prefetch-control\" content=\"off\">" +
            body
    }

    /**
     * A page showing [svg] as an image, where it cannot run scripts or load anything. Its plate
     * stays light: SVGs without a background are drawn for paper. Screen readers announce [title].
     */
    fun imagePage(svg: ByteString, title: String): String =
        "<!doctype html><meta charset=\"utf-8\">" +
            "<meta http-equiv=\"Content-Security-Policy\" content=\"$POLICY\">" +
            "<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">" +
            "<style>html,body{margin:0;height:100%;background:#fff}" +
            // Fills the page even for an SVG that states no size.
            "body{padding:16px;box-sizing:border-box}" +
            "img{width:100%;height:100%;object-fit:contain}</style>" +
            "<img alt=\"${attribute(title)}\" src=\"data:image/svg+xml;base64,${svg.base64()}\">"

    private fun attribute(text: String) =
        text.replace("&", "&amp;").replace("\"", "&quot;").replace("<", "&lt;")

    private val script = Regex("<script[\\s>/]|\\son[a-z]+\\s*=", RegexOption.IGNORE_CASE)
    private val remote =
        Regex(
            "(?:src|href|srcset|data|poster)\\s*=\\s*[\"']?\\s*(?:https?:)?//(?!www\\.w3\\.org/)" +
                "|url\\(\\s*[\"']?\\s*(?:https?:)?//|@import",
            RegexOption.IGNORE_CASE,
        )
    private val anchors = Regex("<a\\s[^>]*>", RegexOption.IGNORE_CASE)

    /** [html] has scripts or loads something: the preview leaves parts of it out. */
    fun incomplete(html: String): Boolean =
        script.containsMatchIn(html) || remote.containsMatchIn(html.replace(anchors, ""))

    /** A link in the page that may be offered to the person, or null for anything else. */
    fun webLink(url: String): String? = url.takeIf {
        (it.startsWith("https://", true) || it.startsWith("http://", true)) &&
            !it.startsWith(ORIGIN, true)
    }
}
