@file:OptIn(androidx.compose.ui.test.ExperimentalTestApi::class)

package com.getdieter.mobile.creation

import androidx.compose.foundation.layout.Column
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.runDesktopComposeUiTest
import com.getdieter.api.v1.HarnessSelection
import com.getdieter.client.v1.AgentAccountOption
import com.getdieter.client.v1.AgentChoice
import com.getdieter.client.v1.AgentControlsState
import com.getdieter.client.v1.AgentModelChoice
import com.getdieter.client.v1.AgentModelGroup
import com.getdieter.client.v1.AgentPickerItem
import com.getdieter.mobile.conversation.agentChipLabel
import kotlin.test.Test
import kotlin.test.assertEquals

/** The model picker grouped by provider account, as the shared UI shows the core's groups. */
class AgentSettingsUiTest {
    private val work =
        AgentModelGroup(
            account_id = "pa_work",
            label = "Work",
            detail = "Claude Max · 62% left",
            ready = true,
            is_default = true,
            models =
                listOf(
                    AgentPickerItem("opus", "Opus 5.5", "For your toughest challenges"),
                    AgentPickerItem("haiku", "Haiku 5.5"),
                ),
            older_models = listOf(AgentPickerItem("claude-opus-4-8", "Opus 4.8")),
        )
    private val home =
        AgentModelGroup(
            account_id = "pa_home",
            label = "Home",
            reason = "Not signed in on box",
            models = listOf(AgentPickerItem("opus", "Opus 5.5")),
            note = "Model list may be out of date",
        )
    private val agent =
        AgentControlsState(
            selection = HarnessSelection("omp", "opus", account_id = "pa_work"),
            provider_label = "Oh My Pi",
            model_label = "Opus 5.5",
            account_label = "Work",
            model_enabled = true,
            account_enabled = true,
            provider_enabled = true,
            // Still listed for other pickers; grouped pickers show no account row.
            accounts =
                listOf(
                    AgentAccountOption("pa_work", "Work"),
                    AgentAccountOption("pa_home", "Home"),
                ),
            model_groups = listOf(work, home),
            advisor_groups = listOf(work),
            advisor_model = "off",
            advisor_label = "Off",
            advisor_enabled = true,
        )

    @Test
    fun theModelPickerShowsAccountsWithTheirModelsAndPicksBoth() = runDesktopComposeUiTest {
        val choices = mutableListOf<AgentChoice>()
        setContent { Column { AgentSettings(agent) { choices += it } } }
        onNodeWithText("Work · Opus 5.5").assertIsDisplayed()
        assertEquals(0, onAllNodesWithTag("picker-account").fetchSemanticsNodes().size)
        onNodeWithTag("picker-model").performClick()
        onNodeWithTag("picker-model-group-pa_work").assertIsDisplayed()
        onNodeWithText("Claude Max · 62% left").assertIsDisplayed()
        onNodeWithText("Not signed in on box").assertIsDisplayed()
        onNodeWithText("Model list may be out of date").assertIsDisplayed()
        onNodeWithTag("picker-model-pa_home-opus").assertIsNotEnabled()
        // Older versions are folded until asked for.
        assertEquals(
            0,
            onAllNodesWithTag("picker-model-pa_work-claude-opus-4-8").fetchSemanticsNodes().size,
        )
        onNodeWithTag("picker-model-folded-pa_work").performClick()
        onNodeWithTag("picker-model-pa_work-claude-opus-4-8").performClick()
        assertEquals(
            listOf(AgentChoice(model_account = AgentModelChoice("claude-opus-4-8", "pa_work"))),
            choices,
        )
    }

    @Test
    fun ohMyPisAdvisorOffersOffThenItsAccountsModels() = runDesktopComposeUiTest {
        val choices = mutableListOf<AgentChoice>()
        setContent { Column { AgentSettings(agent) { choices += it } } }
        onNodeWithTag("picker-advisor").assertIsDisplayed()
        onNodeWithTag("picker-advisor").performClick()
        onNodeWithTag("picker-advisor-pa_work-haiku").performClick()
        onNodeWithTag("picker-advisor").performClick()
        onNodeWithTag("picker-advisor-off").performClick()
        assertEquals(
            listOf(
                AgentChoice(advisor = AgentModelChoice("haiku", "pa_work")),
                AgentChoice(advisor = AgentModelChoice("off", "")),
            ),
            choices,
        )
    }

    @Test
    fun theComposerChipNamesTheAccountOnlyAmongSeveral() {
        assertEquals("Oh My Pi · Work · Opus 5.5", agentChipLabel(agent))
        assertEquals("Work · Opus 5.5", agentChipLabel(agent, withProvider = false))
        val single = agent.copy(model_groups = listOf(work), effort_label = "High")
        assertEquals("Oh My Pi · Opus 5.5 · High", agentChipLabel(single))
        assertEquals("Opus 5.5", modelTitle(single))
    }

    @Test
    fun newTaskPicksAccountsAndModelsIndependently() = runDesktopComposeUiTest {
        val choices = mutableListOf<AgentChoice>()
        val ready = agent.copy(model_groups = listOf(work, home.copy(ready = true)))
        setContent { Column { AgentSettings(ready, separateAccount = true) { choices += it } } }
        onNodeWithText("Opus 5.5").assertIsDisplayed()
        onNodeWithTag("picker-account").performClick()
        onNodeWithTag("picker-account-pa_home").performClick()
        onNodeWithTag("picker-model").performClick()
        assertEquals(0, onAllNodesWithTag("picker-model-pa_home-opus").fetchSemanticsNodes().size)
        onNodeWithTag("picker-model-pa_work-haiku").performClick()
        assertEquals(
            listOf(
                AgentChoice(account = "pa_home"),
                AgentChoice(model_account = AgentModelChoice("haiku", "pa_work")),
            ),
            choices,
        )
    }
}
