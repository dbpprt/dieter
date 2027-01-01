package com.getdieter.core.schedules

import com.getdieter.api.v1.Board
import com.getdieter.api.v1.Checkout
import com.getdieter.api.v1.Project
import com.getdieter.core.reviews.ReviewerForm
import com.getdieter.core.runtime.CoreException
import com.getdieter.core.store.WorkspaceStore
import com.getdieter.core.sync.DirectoryProjection
import com.getdieter.core.testing.offlineSessions
import com.getdieter.core.testing.unreachableChoice
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.test.runTest

class SchedulesTest {
    private fun store(): WorkspaceStore =
        WorkspaceStore().apply {
            applyDirectory(
                DirectoryProjection(
                    projects =
                        mapOf(
                            "p" to
                                Project(
                                    id = "p",
                                    name = "Dieter",
                                    checkouts =
                                        listOf(
                                            Checkout(id = "c1", project_id = "p", daemon_id = "d1")
                                        ),
                                )
                        ),
                    boards =
                        mapOf(
                            "p" to
                                listOf(
                                    Board(id = "b1", project_id = "p"),
                                    Board(id = "b2", project_id = "p"),
                                )
                        ),
                ),
                loaded = true,
            )
        }

    private fun schedules(
        scope: CoroutineScope,
        reviewByDefault: Boolean = ReviewerForm.DEFAULT_ON,
    ): Schedules =
        store().let {
            Schedules(offlineSessions(), it, unreachableChoice(it), scope) { reviewByDefault }
        }

    @Test
    fun aNewDraftStartsOnTheProjectsBoardAndCheckout() = runTest {
        val schedules = schedules(backgroundScope)
        assertFailsWith<CoreException> { schedules.draft(null, null, null, "UTC") }
        schedules.bind("p")
        val draft = schedules.draft(null, null, "b2", "Europe/Berlin")
        assertEquals(
            listOf(
                "p",
                "c1",
                "b2",
                "Europe/Berlin",
                "0 9 * * 1-5",
                "Scheduled work · {{date}}",
                "worktree",
                "",
            ),
            listOf(
                draft.project_id,
                draft.checkout_id,
                draft.board_id,
                draft.timezone,
                draft.cron,
                draft.title_template,
                draft.workspace_mode,
                draft.provider,
            ),
        )
        val fallback = schedules.draft(null, "gone", "gone", " ")
        assertEquals(
            listOf("c1", "b1", "UTC"),
            listOf(fallback.checkout_id, fallback.board_id, fallback.timezone),
            "the only checkout, the first board, and UTC",
        )
        assertEquals(true, draft.code_review, "no reviewer setting saved")
    }

    @Test
    fun aNewDraftsCodeReviewFollowsTheReviewerDefault() = runTest {
        val schedules = schedules(backgroundScope, reviewByDefault = false)
        schedules.bind("p")
        assertEquals(false, schedules.draft(null, null, null, "UTC").code_review)
    }

    @Test
    fun aFailedChangeIsTheViewsActionError() = runTest {
        val schedules = schedules(backgroundScope)
        schedules.bind("p")
        assertFailsWith<CoreException> { schedules.setEnabled("gone", enabled = false) }
        assertEquals(
            "The schedule is no longer available.",
            schedules.view.value.actionError,
            "a schedule that is gone is reported like any failed change",
        )
        schedules.clearActionError()
        assertEquals(null, schedules.view.value.actionError)
    }

    @Test
    fun aPendingPreviewShowsUntilTheEditorCloses() = runTest {
        val schedules = schedules(backgroundScope)
        schedules.bind("p")
        schedules.preview("0 9 * * 1-5", "UTC")
        assertTrue(schedules.view.value.previewLoading)
        schedules.preview(" ", "UTC")
        assertFalse(schedules.view.value.previewLoading, "a blank timing previews nothing")
        schedules.preview("0 9 * * *", "UTC")
        assertTrue(schedules.view.value.previewLoading)
        schedules.closeEditor()
        assertFalse(schedules.view.value.previewLoading)
        schedules.preview("0 9 * * *", "UTC")
        schedules.bind("q")
        assertFalse(schedules.view.value.previewLoading, "another project starts without a preview")
    }
}
