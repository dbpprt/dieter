package com.getdieter.core.client

import com.getdieter.client.v1.Artifact as ClientArtifact
import com.getdieter.client.v1.ArtifactCommand
import com.getdieter.client.v1.ArtifactKind as ClientArtifactKind
import com.getdieter.client.v1.ArtifactSlice
import com.getdieter.client.v1.ArtifactVersion as ClientArtifactVersion
import com.getdieter.client.v1.Result
import com.getdieter.client.v1.TimelineArtifact
import com.getdieter.core.artifacts.Artifact
import com.getdieter.core.artifacts.ArtifactKind
import com.getdieter.core.artifacts.ArtifactRef
import com.getdieter.core.artifacts.ArtifactView
import com.getdieter.core.artifacts.ArtifactViewer
import com.getdieter.core.artifacts.Artifacts
import com.getdieter.core.runtime.Timestamps

/** The result is the viewer after [command]. */
internal fun ArtifactViewer.execute(command: ArtifactCommand): Result {
    command.open_?.let { open(it.card_id, it.artifact_id, it.version) }
    command.show_version?.let { show(it.version) }
    command.retry?.let { retry() }
    command.close?.let { close() }
    return Result(artifact = artifactSlice(view.value, documentUnchanged = false))
}

internal fun artifactSlice(view: ArtifactView, documentUnchanged: Boolean): ArtifactSlice =
    ArtifactSlice(
        card_id = view.cardId,
        daemon_id = view.daemonId,
        artifact = view.artifact?.let(::clientArtifact),
        version = view.version,
        document = view.document.takeUnless { documentUnchanged },
        document_unchanged = documentUnchanged,
        loading = view.loading,
        error = view.error.orEmpty(),
        waiting = view.waiting,
        notice = view.notice.orEmpty(),
        newer_version = view.newerVersion ?: 0,
        kind = view.kind?.let(::artifactKind) ?: ClientArtifactKind.ARTIFACT_KIND_UNSPECIFIED,
    )

internal fun clientArtifact(artifact: Artifact): ClientArtifact =
    ClientArtifact(
        id = artifact.id,
        kind = artifactKind(artifact.kind),
        title = artifact.title,
        kind_label = Artifacts.kindLabel(artifact.kind, artifact.path),
        path = artifact.path,
        url = artifact.url,
        versions =
            artifact.versions.map { version ->
                val shown = version.latest
                ClientArtifactVersion(
                    number = version.number,
                    presentation_id = shown.id,
                    title = Artifacts.title(shown),
                    line = shown.line,
                    message_id = shown.message_id,
                    created_at_millis =
                        Timestamps.parse(shown.created_at)?.toEpochMilliseconds() ?: 0,
                    size = shown.size,
                    size_label = Artifacts.sizeLabel(shown),
                )
            },
        machine_only = artifact.url.isNotEmpty() && Artifacts.machineOnly(artifact.url),
        subtitle = Artifacts.listSubtitle(artifact),
    )

internal fun timelineArtifact(ref: ArtifactRef): TimelineArtifact =
    TimelineArtifact(
        artifact_id = ref.artifact.id,
        version = ref.version.number,
        kind = artifactKind(Artifacts.kind(ref.version.latest)),
        title = Artifacts.title(ref.version.latest),
        subtitle = Artifacts.subtitle(ref.version.latest),
        version_label = Artifacts.versionLabel(ref),
        superseded = ref.superseded,
        accessibility_label = Artifacts.accessibilityLabel(ref),
    )

private fun artifactKind(kind: ArtifactKind): ClientArtifactKind =
    when (kind) {
        ArtifactKind.MARKDOWN -> ClientArtifactKind.ARTIFACT_KIND_MARKDOWN
        ArtifactKind.CODE -> ClientArtifactKind.ARTIFACT_KIND_CODE
        ArtifactKind.TEXT -> ClientArtifactKind.ARTIFACT_KIND_TEXT
        ArtifactKind.HTML -> ClientArtifactKind.ARTIFACT_KIND_HTML
        ArtifactKind.IMAGE -> ClientArtifactKind.ARTIFACT_KIND_IMAGE
        ArtifactKind.SVG -> ClientArtifactKind.ARTIFACT_KIND_SVG
        ArtifactKind.PDF -> ClientArtifactKind.ARTIFACT_KIND_PDF
        ArtifactKind.LINK -> ClientArtifactKind.ARTIFACT_KIND_LINK
        ArtifactKind.FILE -> ClientArtifactKind.ARTIFACT_KIND_FILE
    }
