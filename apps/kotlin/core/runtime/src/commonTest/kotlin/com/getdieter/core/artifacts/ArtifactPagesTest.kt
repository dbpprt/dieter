package com.getdieter.core.artifacts

import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNull
import kotlin.test.assertTrue
import okio.ByteString.Companion.encodeUtf8

class ArtifactPagesTest {
    @Test
    fun thePolicyPrecedesEverythingInThePage() {
        val page =
            ArtifactPages.page("\uFEFF\n<!DOCTYPE html>\n<html lang=\"en\"><head><title>A</title>")
        assertTrue(page.startsWith("<!DOCTYPE html><meta charset=\"utf-8\"><meta http-equiv="))
        assertTrue(page.indexOf("default-src 'none'") < page.indexOf("<title>"))
        assertTrue(ArtifactPages.page("<p>Plain").endsWith("<p>Plain"))
        assertFalse("script-src" in ArtifactPages.POLICY || "http" in ArtifactPages.POLICY)
    }

    @Test
    fun tagsThatConnectOrNestAreInert() {
        val page =
            ArtifactPages.page(
                "<LINK rel=preconnect href=//t.example><link/rel=dns-prefetch href=//t.example>" +
                    "<iframe srcdoc=\"&lt;link rel=preconnect href=//t.example&gt;\"></iframe>" +
                    "<base href=//t.example><object data=x></object><linearGradient id=g>"
            )
        for (tag in
            listOf("<link", "<iframe", "</iframe", "<base", "<object", "</object")) assertFalse(
            page.contains(tag, ignoreCase = true),
            tag,
        )
        assertTrue("<linearGradient id=g>" in page)
    }

    @Test
    fun anSvgIsShownAsAnImage() {
        val svg = "<svg xmlns=\"http://www.w3.org/2000/svg\"><script>alert(1)</script></svg>"
        val page = ArtifactPages.imagePage(svg.encodeUtf8(), "A \"quoted\" <chart>")
        assertFalse("<script" in page || "<svg" in page)
        assertTrue("alt=\"A &quot;quoted&quot; &lt;chart>\"" in page)
        assertTrue("src=\"data:image/svg+xml;base64,${svg.encodeUtf8().base64()}\"" in page)
    }

    @Test
    fun saysWhenThePreviewLeavesSomethingOut() {
        assertFalse(
            ArtifactPages.incomplete(
                "<style>p{color:red}</style><a class=x href=\"https://example.com\">Docs</a>" +
                    "<svg xmlns=\"http://www.w3.org/2000/svg\"></svg><img src=\"data:image/png,\">"
            )
        )
        assertTrue(ArtifactPages.incomplete("<script>draw()</script>"))
        assertTrue(ArtifactPages.incomplete("<body onload=draw()>"))
        assertTrue(ArtifactPages.incomplete("<img src=//cdn.example/a.png>"))
        assertTrue(ArtifactPages.incomplete("<style>@import 'a.css'</style>"))
        assertTrue(ArtifactPages.incomplete("<p style=\"background:url(https://a.example/b)\">"))
    }

    @Test
    fun onlyWebLinksAreOffered() {
        assertEquals("https://example.com/a", ArtifactPages.webLink("https://example.com/a"))
        for (url in
            listOf(
                "javascript:alert(1)",
                "intent://x#Intent;end",
                "file:///etc/hosts",
                "tel:123",
                ArtifactPages.ORIGIN + "other.html",
            )) assertNull(ArtifactPages.webLink(url), url)
    }
}
