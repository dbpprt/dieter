package com.getdieter.core.composition

import com.getdieter.api.v1.Board
import com.getdieter.api.v1.Checkout
import com.getdieter.api.v1.Harness
import com.getdieter.api.v1.HarnessModel
import com.getdieter.api.v1.HarnessSelection
import com.getdieter.api.v1.Lane
import com.getdieter.api.v1.Project
import com.getdieter.api.v1.ProviderOption
import com.getdieter.api.v1.ProviderOptionChoice
import com.getdieter.api.v1.ProviderOptionCondition
import com.getdieter.client.v1.AgentOptionKind
import com.getdieter.core.client.agentControlsState
import com.getdieter.core.client.creationPreview
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertNull
import kotlin.test.assertTrue

/**
 * An agent's form as its catalog entry describes it (Strix's: what to test, an address that only a
 * running app needs, folded settings, no prompt needed, always a new worktree).
 */
class AgentFormTest {
    private val strix =
        Harness(
            id = "strix",
            name = "Strix",
            default_model = "default",
            models = listOf(HarnessModel(id = "default", name = "Set in credentials")),
            prompt_optional = true,
            prompt_placeholder = "Anything to focus on?",
            workspace = "worktree",
            notice = "Docker isn't running on this machine.",
            options =
                listOf(
                    ProviderOption(
                        id = "test",
                        name = "What to test",
                        type = "enum",
                        default_value = "code",
                        choices =
                            listOf(
                                ProviderOptionChoice("code", "Code", "Reads the code."),
                                ProviderOptionChoice("app", "Running app", "From outside."),
                                ProviderOptionChoice("both", "Code and running app", "Both."),
                            ),
                    ),
                    ProviderOption(
                        id = "targets",
                        name = "App address",
                        type = "string",
                        placeholder = "http://localhost:3000",
                        required = true,
                        show_when = ProviderOptionCondition("test", listOf("app", "both")),
                    ),
                    ProviderOption(
                        id = "scope",
                        name = "Code to check",
                        type = "enum",
                        default_value = "full",
                        choices =
                            listOf(ProviderOptionChoice("full"), ProviderOptionChoice("changes")),
                        show_when = ProviderOptionCondition("test", listOf("code", "both")),
                    ),
                    ProviderOption(
                        id = "credentials",
                        name = "Credentials",
                        type = "string",
                        default_value = "strix",
                        mutable = true,
                        advanced = true,
                    ),
                ),
        )
    private val project =
        Project(
            id = "p",
            base_branch = "main",
            checkouts = listOf(Checkout(id = "k", daemon_id = "mac")),
        )
    private val board =
        Board(
            id = "b",
            project_id = "p",
            lanes = listOf(Lane("todo", "Todo"), Lane("running", "Running")),
        )

    private fun plan(options: Map<String, String> = emptyMap(), prompt: String = "") =
        Creation.plan(
            CreationInput(
                project,
                board = board,
                checkoutId = "k",
                lane = "running",
                prompt = prompt,
                selection = HarnessSelection("strix", "default", "", options),
                workspaceMode = WorkspaceMode.PROJECT,
            ),
            CreationDestinations(online = setOf("mac"), catalogs = mapOf("mac" to listOf(strix))),
        )

    @Test
    fun aCodeScanNeedsNoPromptAndIsTitledFromWhatItTests() {
        val plan = plan()
        assertNull(plan.problem)
        val preview = creationPreview(plan)
        assertEquals("Strix: Code", preview.title)
        assertEquals("Anything to focus on?", preview.prompt_placeholder)
        val request = Creation.request(plan.input, plan.controls.harness)
        assertEquals("Strix: Code", request.title)
        assertEquals("", request.prompt)
        assertEquals(false, request.auto_generate_title)
    }

    @Test
    fun theAgentFixesANewWorktree() {
        val plan = plan()
        assertTrue(plan.workspaceLocked)
        assertEquals(WorkspaceMode.WORKTREE, plan.input.workspaceMode)
        assertTrue(creationPreview(plan).workspace_locked)
        assertEquals("worktree", Creation.request(plan.input, plan.controls.harness).workspace_mode)
    }

    @Test
    fun aRunningAppNeedsItsAddressAndHidesTheCodeScope() {
        assertEquals("Enter the app address.", plan(mapOf("test" to "app")).problem)
        val plan = plan(mapOf("test" to "app", "targets" to "http://localhost:3000"))
        assertNull(plan.problem)
        val agent = agentControlsState(plan.controls)
        assertEquals(listOf("test", "targets"), agent.options.map { it.id })
        assertEquals(listOf("credentials"), agent.advanced_options.map { it.id })
        assertEquals("Strix: Running app · http://localhost:3000", creationPreview(plan).title)
    }

    @Test
    fun codeHidesTheAddressAndListsChoicesThatExplainThemselves() {
        val agent = agentControlsState(plan().controls)
        assertEquals(listOf("test", "scope"), agent.options.map { it.id })
        assertEquals(AgentOptionKind.AGENT_OPTION_KIND_CHOICE_LIST, agent.option_kinds["test"])
        assertEquals(AgentOptionKind.AGENT_OPTION_KIND_CHOICE, agent.option_kinds["scope"])
        assertEquals(AgentOptionKind.AGENT_OPTION_KIND_TEXT, agent.option_kinds["credentials"])
        assertEquals("strix", agent.option_values["credentials"])
        assertEquals("Docker isn't running on this machine.", agent.notice)
    }

    @Test
    fun theSummarySaysWhatTheFormListsSoAQuickTaskShowsIt() {
        assertEquals(
            "Running · Worktree · Strix / Set in credentials · Running app",
            creationPreview(plan(mapOf("test" to "app", "targets" to "http://localhost:3000")))
                .summary,
        )
    }

    @Test
    fun aPromptStillTitlesTheTask() {
        val plan = plan(prompt = "Check the login form")
        assertEquals("Check the login form", creationPreview(plan).title)
    }
}
