package com.getdieter.mobile.tools

import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import com.getdieter.api.v1.CodeReview
import com.getdieter.api.v1.CodeReviewTarget
import com.getdieter.client.v1.CodeReviewStart
import com.getdieter.client.v1.ReviewSlice
import com.getdieter.mobile.design.*
import com.getdieter.mobile.store.MobileStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** Edit a target, then inspect the owner's frozen comparison before starting it. */
@Composable
internal fun ReviewTargetSheet(store: MobileStore, review: ReviewSlice, dismiss: () -> Unit) {
    val scope = rememberCoroutineScope()
    val commit = review.selected_commit
    val currentPath = review.checkout?.selection?.path ?: review.selected_path
    var kind by remember { mutableStateOf("workspace") }
    var head by remember { mutableStateOf("HEAD") }
    var base by remember { mutableStateOf("") }
    var tree by remember { mutableStateOf("") }
    var paths by remember { mutableStateOf("") }
    var focus by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val target =
        CodeReviewTarget(
            kind = kind,
            head = if (kind == "commit" || kind == "branch") head else "",
            base = if (kind == "branch" || kind == "working") base else "",
            worktree = if (kind == "working") tree else "",
            paths = paths.lines().filter { it.isNotBlank() },
        )
    var linked by remember(review.card_id) { mutableStateOf(emptyList<String>()) }
    var preview by remember(review.card_id, target) { mutableStateOf<CodeReview?>(null) }
    val selection = preview?.scope
    fun submit(start: Boolean) {
        if (busy) return
        busy = true
        error = ""
        val request =
            CodeReviewStart(
                card_id = review.card_id,
                focus = focus,
                target = target,
                preview = !start,
                expected_revision = if (start) selection?.revision.orEmpty() else "",
            )
        scope.launch {
            try {
                val result = store.conversation.reviewChanges(request)
                if (result.status == "running") dismiss()
                else {
                    preview = result
                    linked = result.scope?.worktrees.orEmpty()
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Throwable) {
                preview = null
                error = failure.message ?: "Could not read review selection."
            } finally {
                busy = false
            }
        }
    }
    Sheet("Review changes", onDismiss = dismiss) {
        FormColumn {
            val kinds = listOf("workspace", "working", "commit", "branch")
            Segmented(
                listOf("Card", "Local", "Commit", "Branch"),
                kinds.indexOf(kind),
                { kind = kinds[it] },
                testTagPrefix = "review-kind",
            )
            if (kind == "workspace")
                Text(
                    "Review the card’s workspace. A shared checkout includes everyone’s uncommitted changes.",
                    style = type.footnote,
                    color = palette.secondaryLabel,
                )
            if (commit.isNotEmpty())
                DButton(
                    "Review this commit",
                    {
                        kind = "commit"
                        head = commit
                        paths = ""
                    },
                    kind = ButtonKind.TONAL,
                )
            else if (currentPath.isNotEmpty())
                DButton("Use selected file", { paths = currentPath }, kind = ButtonKind.TONAL)
            if (kind == "working") {
                MobileTextField(
                    tree,
                    { tree = it },
                    Modifier.fillMaxWidth(),
                    label = { Text("Linked worktree (optional)") },
                    singleLine = true,
                )
                if (linked.isNotEmpty()) {
                    linked.forEach { path ->
                        DButton(path, { tree = path }, kind = ButtonKind.TONAL)
                    }
                }
            }
            if (kind == "working" || kind == "branch")
                MobileTextField(
                    base,
                    { base = it },
                    Modifier.fillMaxWidth(),
                    label = {
                        Text(
                            if (kind == "branch") "Base branch or commit"
                            else "Include commits since (optional)"
                        )
                    },
                    singleLine = true,
                )
            if (kind == "branch" || kind == "commit")
                MobileTextField(
                    head,
                    { head = it },
                    Modifier.fillMaxWidth(),
                    label = { Text("Branch or commit ID") },
                    singleLine = true,
                )
            MobileTextField(
                paths,
                { paths = it },
                Modifier.fillMaxWidth().testTag("review-paths"),
                label = { Text("Files or folders, one per line") },
                placeholder = { Text("All changed files") },
                maxLines = 5,
            )
            MobileTextField(
                focus,
                { focus = it },
                Modifier.fillMaxWidth(),
                label = { Text("Focus (optional)") },
                maxLines = 3,
            )
            if (error.isNotEmpty()) Text(error, color = palette.destructive)
            if (selection != null) {
                Text(selection.label, style = type.headline, color = palette.label)
                if (kind == "workspace" && linked.isNotEmpty())
                    DButton(
                        "Choose a linked worktree",
                        { kind = "working" },
                        kind = ButtonKind.TONAL,
                    )
                if (selection.unmatched.isNotEmpty())
                    Text(
                        "Unmatched paths · " + selection.unmatched.joinToString(),
                        color = palette.secondaryLabel,
                    )
                if (selection.reason.isNotEmpty())
                    Text(preview?.summary.orEmpty(), color = palette.secondaryLabel)
                if (selection.files.isNotEmpty()) {
                    Text(
                        selection.files.joinToString("\n"),
                        style = type.footnote,
                        color = palette.secondaryLabel,
                    )
                    val more = (preview?.files_changed ?: 0) - selection.files.size
                    if (more > 0)
                        Text(
                            "… $more more files",
                            style = type.footnote,
                            color = palette.secondaryLabel,
                        )
                }
            }
            val ready = selection?.reason == ""
            DButton(
                if (ready) "Start review" else "Preview changes",
                { submit(ready) },
                Modifier.fillMaxWidth().testTag("review-submit"),
                enabled = !busy,
                loading = busy,
            )
        }
    }
}
