package com.getdieter.core.selection

import com.getdieter.api.v1.EffortConfig
import com.getdieter.api.v1.EffortOption
import com.getdieter.api.v1.Harness
import com.getdieter.api.v1.HarnessAccountModels
import com.getdieter.api.v1.HarnessCapability
import com.getdieter.api.v1.HarnessCatalog
import com.getdieter.api.v1.HarnessModel
import com.getdieter.api.v1.HarnessSelection
import com.getdieter.api.v1.MemorySettings
import com.getdieter.api.v1.Project
import com.getdieter.api.v1.ProviderOption
import com.getdieter.api.v1.ProviderOptionChoice
import com.getdieter.client.v1.AgentChoice
import com.getdieter.client.v1.AgentModelChoice
import com.getdieter.core.client.ClientFailure
import com.getdieter.core.client.agentControlsState
import com.getdieter.core.client.choosing
import com.getdieter.core.client.rules.CreationExports
import com.getdieter.core.composition.Creation
import com.getdieter.core.composition.CreationInput
import com.getdieter.core.composition.CreationMemory
import com.getdieter.core.memory.MemoryForm
import com.getdieter.core.providers.AccountChoice
import com.getdieter.core.providers.AgentAccountRules
import com.getdieter.core.providers.ProviderFixtures
import com.getdieter.core.providers.ProviderFixtures.CHATGPT_TEAM
import com.getdieter.core.providers.ProviderFixtures.CLAUDE_HOME
import com.getdieter.core.providers.ProviderFixtures.CLAUDE_WORK
import com.getdieter.core.providers.ProviderFixtures.account
import com.getdieter.core.providers.ProviderFixtures.default
import com.getdieter.core.providers.ProviderFixtures.login
import com.getdieter.core.providers.ProviderFixtures.usage
import com.getdieter.core.providers.ProviderKinds
import com.getdieter.core.providers.ProvidersPresenter
import com.getdieter.core.runtime.SilentLogger
import com.getdieter.core.storage.CoreStorage
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlin.time.Instant
import okio.Path.Companion.toPath
import okio.fakefilesystem.FakeFileSystem

/** The model picker grouped by provider account: choosing a model chooses its account. */
class ModelGroupsTest {
    private val lab = "pa_ffffffffffffffffffffffffff"
    private val web = "pa_dddddddddddddddddddddddddd"

    private val betweenTurns =
        listOf(
            HarnessCapability("model-selection", "between-turns"),
            HarnessCapability("effort-selection", "between-turns"),
            HarnessCapability("account-selection", "between-turns"),
        )
    private val efforts =
        EffortConfig(
            options =
                listOf("low", "medium", "high").map {
                    EffortOption(it, it.replaceFirstChar(Char::uppercaseChar))
                }
        )

    private fun model(
        id: String,
        name: String,
        effort: String = "medium",
        older: Boolean = false,
        description: String = "",
    ) =
        HarnessModel(
            id = id,
            name = name,
            default_effort = effort,
            efforts = listOf("low", "medium", "high"),
            description = description,
            older = older,
        )

    /** Work lists its own models, Home a stale list without Haiku; Lab has none on the machine. */
    private val claudeCode =
        Harness(
            id = "claude-code",
            name = "Claude Code",
            default_model = "sonnet",
            models = listOf(HarnessModel("sonnet", "Sonnet"), HarnessModel("opus", "Opus")),
            capabilities = betweenTurns,
            effort = efforts,
            account_models =
                listOf(
                    HarnessAccountModels(
                        account_id = CLAUDE_WORK,
                        models =
                            listOf(
                                model(
                                    "opus",
                                    "Opus 5.5",
                                    "high",
                                    description = "For your toughest challenges",
                                ),
                                model("sonnet", "Sonnet 5.5"),
                                model("haiku", "Haiku 5.5", "low"),
                                model("claude-opus-4-8", "Opus 4.8", "high", older = true),
                            ),
                        default_model = "opus",
                        fetched_at = "2026-11-29T10:00:00Z",
                    ),
                    HarnessAccountModels(
                        account_id = CLAUDE_HOME,
                        models = listOf(model("opus", "Opus 5.5", "high")),
                        default_model = "opus",
                        stale = true,
                    ),
                ),
        )

    private val codex =
        Harness(
            id = "codex",
            name = "Codex",
            default_model = "gpt-5.6-sol",
            models = listOf(HarnessModel("gpt-5.6-sol", "GPT-5.6 Sol", default_effort = "high")),
            capabilities = betweenTurns,
            effort = efforts,
            account_models =
                listOf(
                    HarnessAccountModels(
                        account_id = CHATGPT_TEAM,
                        models =
                            listOf(
                                model("gpt-6.2-sol", "GPT-6.2 Sol", "low"),
                                model("gpt-6.2-astra", "GPT-6.2 Astra"),
                                model("gpt-6-sol", "GPT-6 Sol", older = true),
                            ),
                        default_model = "gpt-6.2-sol",
                    )
                ),
        )

    private val pi =
        Harness(id = "pi", name = "Pi", default_model = "m", models = listOf(HarnessModel("m")))

    private val opus = "anthropic/claude-opus-5-5"
    private val sonnet = "anthropic/claude-sonnet-5-5"
    private val opus48 = "anthropic/claude-opus-4-8"
    private val sol = "openai-codex/gpt-6.2-sol"
    private val oldSol = "openai-codex/gpt-6-sol"

    /** Oh My Pi: Work and Team list their models under its selectors; Box login has no list. */
    private val omp =
        Harness(
            id = "omp",
            name = "Oh My Pi",
            default_model = sonnet,
            models = listOf(HarnessModel(sonnet, "Claude Sonnet 5.5"), HarnessModel(oldSol)),
            capabilities = betweenTurns,
            effort = efforts,
            options =
                listOf(
                    ProviderOption(
                        id = "advisor_model",
                        type = "enum",
                        default_value = "off",
                        mutable = true,
                        choices = listOf(ProviderOptionChoice("off", "Off")),
                    ),
                    ProviderOption(
                        id = "advisor_effort",
                        type = "enum",
                        default_value = "medium",
                        mutable = true,
                        choices = listOf(ProviderOptionChoice("medium")),
                    ),
                    ProviderOption(id = "advisor_account", type = "string", mutable = true),
                ),
            account_models =
                listOf(
                    HarnessAccountModels(
                        account_id = CLAUDE_WORK,
                        models =
                            listOf(
                                model(opus, "Opus 5.5", "high"),
                                model(sonnet, "Sonnet 5.5"),
                                model(opus48, "Opus 4.8", older = true),
                            ),
                    ),
                    HarnessAccountModels(
                        account_id = CHATGPT_TEAM,
                        models = listOf(model(sol, "GPT-6.2 Sol", "low")),
                    ),
                ),
        )

    private val harnesses = listOf(claudeCode, codex, pi, omp)
    private val boxLogin = "pa_eeeeeeeeeeeeeeeeeeeeeeeeee"

    /**
     * Work (Claude's default, Max with 62% left) and Home (Pro) are signed in on box, Lab is not;
     * Team (ChatGPT's default) and Box login are ChatGPT logins Oh My Pi may use, Web is not.
     */
    private val providers =
        ProviderFixtures.view(
            account(CLAUDE_WORK, "claude", "Work", omp = true),
            account(CLAUDE_HOME, "claude", "Home"),
            account(lab, "claude", "Lab"),
            account(CHATGPT_TEAM, "chatgpt", "Team", method = "codex"),
            account(boxLogin, "chatgpt", "Box login", method = "host"),
            account(web, "chatgpt", "Web", method = "siwc"),
            default("claude", CLAUDE_WORK),
            default("chatgpt", CHATGPT_TEAM),
            login(
                CLAUDE_WORK,
                "box",
                usage = usage("2026-11-29T11:00:00Z", "five_hour" to 38.0, "weekly" to 12.0),
            ),
            login(CLAUDE_HOME, "box", usage = usage("2026-11-29T11:00:00Z", plan = "pro")),
            login(CHATGPT_TEAM, "box"),
            login(boxLogin, "box"),
            login(web, "box"),
        )

    private fun controls(selection: HarnessSelection, locked: Boolean = false) =
        AgentControls(
            selection,
            harnesses,
            locked = locked,
            accounts = AgentAccountRules.forMachine(providers, "box"),
        )

    @Test
    fun eachAccountGroupsTheModelsItOffers() {
        val state = agentControlsState(controls(HarnessSelection("claude-code", "opus")))
        assertEquals(
            listOf("Work", "Home", "Lab"),
            state.model_groups.map { it.label },
            "the default first, then as Settings › Providers lists them",
        )
        val (work, home, lab) = state.model_groups
        assertEquals("Claude Max · 62% left", work.detail)
        assertTrue(work.ready)
        assertTrue(work.is_default)
        assertEquals("", work.note)
        assertEquals(listOf("opus", "sonnet", "haiku"), work.models.map { it.id })
        assertEquals(listOf("Opus 5.5", "Sonnet 5.5", "Haiku 5.5"), work.models.map { it.name })
        assertEquals("For your toughest challenges", work.models.first().detail)
        assertEquals(listOf("Opus 4.8"), work.older_models.map { it.name })

        assertEquals("Claude Pro", home.detail, "no usage numbers yet")
        assertEquals(ModelGroups.STALE_NOTE, home.note)
        assertEquals(listOf("opus"), home.models.map { it.id })

        assertFalse(lab.ready, "not signed in here, but still listed")
        assertEquals("Not signed in on box", lab.reason)
        assertEquals("", lab.detail)
        assertEquals(
            listOf("sonnet", "opus"),
            lab.models.map { it.id },
            "without a list of its own, the machine's",
        )

        assertEquals(CLAUDE_WORK, state.selection?.account_id)
        assertEquals("Opus 5.5", state.model_label, "named as the account lists it")
        // The flat list and the account picker stay for pickers without groups.
        assertEquals(listOf("sonnet", "opus"), state.models.map { it.id })
        assertEquals(3, state.accounts.size)
        // Agents without accounts have no groups and no advisor.
        val piState = agentControlsState(controls(HarnessSelection("pi", "m")))
        assertTrue(piState.model_groups.isEmpty())
        assertTrue(piState.advisor_groups.isEmpty())
        assertEquals("", piState.advisor_model)
        assertEquals("", piState.advisor_label)
    }

    @Test
    fun theDetailSaysThePlanAndTheUsageLeftThatAreKnown() {
        fun detail(plan: String, remaining: Int?, provider: String = ProviderKinds.CLAUDE) =
            ModelGroups.detail(
                provider,
                AccountChoice("a", "A", plan = plan, remaining = remaining),
            )
        assertEquals("Claude Max · 62% left", detail("max", 62))
        assertEquals("ChatGPT Pro", detail("pro", null, ProviderKinds.CHATGPT))
        assertEquals("8% left", detail("", 8))
        assertEquals("", detail("", null))
        assertEquals("Claude Ultra · 0% left", detail("Claude Ultra", 0), "no doubled name")
    }

    @Test
    fun theCurrentModelShowsInItsAccountsGroupEvenWhenNotOffered() {
        val state =
            agentControlsState(
                controls(HarnessSelection("claude-code", "haiku", account_id = CLAUDE_HOME))
            )
        val home = state.model_groups.single { it.account_id == CLAUDE_HOME }
        assertEquals(listOf("opus", "haiku"), home.models.map { it.id })
        assertEquals("Haiku 5.5", home.models.last().name)
        assertEquals(ModelGroups.NOT_OFFERED, home.models.last().detail)
        assertEquals("Haiku 5.5", state.model_label)
        val work = state.model_groups.single { it.account_id == CLAUDE_WORK }
        assertTrue(work.models.none { it.detail == ModelGroups.NOT_OFFERED })
        assertEquals(listOf("opus", "sonnet", "haiku"), work.models.map { it.id })
    }

    @Test
    fun pickingAModelInAGroupPicksItsAccount() {
        val open = controls(HarnessSelection("claude-code", "opus", effort = "high"))
        val haiku =
            open.choosing(AgentChoice(model_account = AgentModelChoice("haiku", CLAUDE_WORK)))
        assertEquals(
            HarnessSelection("claude-code", "haiku", "low", account_id = CLAUDE_WORK),
            haiku,
            "the model's default effort",
        )
        assertEquals("Haiku 5.5", agentControlsState(open.copy(selection = haiku)).model_label)
        assertEquals(
            "claude-opus-4-8",
            open
                .choosing(
                    AgentChoice(model_account = AgentModelChoice("claude-opus-4-8", CLAUDE_WORK))
                )
                .model,
            "older versions too",
        )
        // The same model on another account changes only the account.
        assertEquals(
            HarnessSelection("claude-code", "opus", "high", account_id = CLAUDE_HOME),
            open.choosing(AgentChoice(model_account = AgentModelChoice("opus", CLAUDE_HOME))),
        )
        // An account without a list offers the machine's models; it is not ready, so sends block.
        val onLab =
            open.copy(
                selection =
                    open.choosing(AgentChoice(model_account = AgentModelChoice("sonnet", lab)))
            )
        assertEquals(lab, onLab.account?.id)
        assertTrue(onLab.accountBlocked)

        for (refused in
            listOf(
                AgentModelChoice("haiku", CLAUDE_HOME),
                AgentModelChoice("opus", CHATGPT_TEAM),
                AgentModelChoice("opus", "pa_gone"),
                AgentModelChoice("gpt-6.2-sol", CLAUDE_WORK),
            )) assertFailsWith<ClientFailure>(refused.toString()) {
            open.choosing(AgentChoice(model_account = refused))
        }
        // Keeping a model the account no longer lists is no change.
        val kept = controls(HarnessSelection("claude-code", "haiku", account_id = CLAUDE_HOME))
        assertEquals(
            kept.selection,
            kept.choosing(AgentChoice(model_account = AgentModelChoice("haiku", CLAUDE_HOME))),
        )

        // A started conversation whose harness keeps the model may still change accounts.
        val fixed =
            AgentControls(
                HarnessSelection("claude-code", "opus", "high"),
                listOf(claudeCode.copy(capabilities = emptyList())),
                locked = true,
                accounts = AgentAccountRules.forMachine(providers, "box"),
            )
        assertEquals(
            CLAUDE_HOME,
            fixed
                .choosing(AgentChoice(model_account = AgentModelChoice("opus", CLAUDE_HOME)))
                .account_id,
        )
        assertFailsWith<ClientFailure> {
            fixed.choosing(AgentChoice(model_account = AgentModelChoice("haiku", CLAUDE_WORK)))
        }
        // The flat model choice accepts a model only an account lists.
        assertEquals("haiku", open.choosing(AgentChoice(model = "haiku")).model)
    }

    @Test
    fun anotherAgentStartsOnAModelItsAccountOffers() {
        val claude = controls(HarnessSelection("claude-code", "opus"))
        val next = claude.choosing(AgentChoice(provider = "codex"))
        assertEquals("gpt-6.2-sol", next.model, "Team does not offer the catalog's default")
        assertEquals("low", next.effort)
        assertEquals("", next.account_id, "the provider default stays implicit")
        assertEquals(
            "sonnet",
            controls(HarnessSelection("codex", "gpt-6.2-sol"))
                .choosing(AgentChoice(provider = "claude-code"))
                .model,
            "Work offers it",
        )
    }

    @Test
    fun ohMyPisGroupsSpanBothProvidersAndItsProviderFollowsTheAccount() {
        val onWork = controls(HarnessSelection("omp", sonnet))
        val state = agentControlsState(onWork)
        assertEquals(
            listOf(CLAUDE_WORK, CHATGPT_TEAM, boxLogin),
            state.model_groups.map { it.account_id },
            "only accounts Oh My Pi may use: Claude's first, then ChatGPT's",
        )
        val (work, team, box) = state.model_groups
        assertEquals(listOf(opus, sonnet), work.models.map { it.id })
        assertEquals(listOf(opus48), work.older_models.map { it.id })
        assertEquals(listOf(sol), team.models.map { it.id })
        assertEquals(
            listOf(oldSol),
            box.models.map { it.id },
            "the machine's models of its provider only",
        )

        val moved =
            onWork.choosing(AgentChoice(model_account = AgentModelChoice(sol, CHATGPT_TEAM)))
        assertEquals(sol, moved.model)
        assertEquals("low", moved.effort)
        assertEquals(CHATGPT_TEAM, moved.account_id)
        val after = onWork.copy(selection = moved)
        assertEquals(ProviderKinds.CHATGPT, after.providerKind)
        assertEquals(CHATGPT_TEAM, agentControlsState(after).selection?.account_id)
        assertEquals("GPT-6.2 Sol", after.modelLabel)
        val toBox = onWork.choosing(AgentChoice(model_account = AgentModelChoice(oldSol, boxLogin)))
        assertEquals(boxLogin, toBox.account_id)
        assertFailsWith<ClientFailure> {
            onWork.choosing(AgentChoice(model_account = AgentModelChoice(sol, web)))
        }
        assertFailsWith<ClientFailure> {
            onWork.choosing(AgentChoice(model_account = AgentModelChoice(sol, CLAUDE_WORK)))
        }
    }

    @Test
    fun anAdvisorAnAccountListsSurvivesValidation() {
        val onWork = controls(HarnessSelection("omp", sonnet))
        val advised = onWork.choosing(AgentChoice(advisor = AgentModelChoice(opus48, CLAUDE_WORK)))
        assertEquals(opus48, advised.provider_options["advisor_model"])
        assertEquals(
            opus48,
            Selections.validated(advised, harnesses).provider_options["advisor_model"],
            "not one of the option's fixed choices, but a model the machine lists",
        )
        val state = agentControlsState(onWork.copy(selection = advised))
        assertEquals("Opus 4.8 · Work", state.advisor_label)
        assertEquals(CLAUDE_WORK, state.advisor_account_id)
        assertEquals(
            "medium",
            state.option_values["advisor_effort"],
            "its thinking shows while it is on",
        )
        assertEquals(listOf("advisor_effort"), state.options.map { it.id })
        // An unknown selector still falls back to the default.
        val unknown =
            advised.copy(
                provider_options = advised.provider_options + ("advisor_model" to "x/unknown")
            )
        assertEquals(
            "off",
            Selections.validated(unknown, harnesses).provider_options["advisor_model"],
        )
    }

    @Test
    fun creationRemembersTheModelAndItsAccount() {
        val files = FakeFileSystem()
        val memory = CreationMemory(CoreStorage(files, "/state".toPath()), SilentLogger)
        val open = controls(HarnessSelection("claude-code", "opus"))
        memory.remember(
            open.choosing(AgentChoice(model_account = AgentModelChoice("opus", CLAUDE_HOME)))
        )
        memory.remember(
            open.choosing(AgentChoice(model_account = AgentModelChoice("haiku", CLAUDE_WORK)))
        )
        val restored = CreationMemory(CoreStorage(files, "/state".toPath()), SilentLogger)
        val selection = restored.selection(harnesses)
        assertEquals("claude-code", selection?.provider)
        assertEquals("haiku", selection?.model, "a model only an account lists is kept")
        assertEquals(CLAUDE_WORK, selection?.account_id)
        val request =
            Creation.request(
                CreationInput(
                    project = Project(id = "p"),
                    chat = true,
                    prompt = "Hi",
                    selection = selection!!,
                )
            )
        assertEquals(CLAUDE_WORK, request.account_id)
        assertEquals("haiku", request.model)
        assertTrue(Selections.supports(harnesses, selection))
    }

    @Test
    fun formsGroupFromTheProvidersSliceAndMemoryKeepsItsAccountPicker() {
        val slice = ProvidersPresenter.slice(providers, Instant.parse("2026-11-29T11:30:00Z"))
        val state =
            CreationExports.agentControls(
                HarnessSelection("claude-code", "opus"),
                HarnessCatalog(harnesses),
                locked = false,
                choice = AgentChoice(model_account = AgentModelChoice("haiku", CLAUDE_WORK)),
                providers = slice,
                daemonId = "box",
            )
        assertEquals("haiku", state.selection?.model)
        assertEquals(CLAUDE_WORK, state.selection?.account_id)
        assertEquals(listOf("Work", "Home", "Lab"), state.model_groups.map { it.label })
        assertEquals("Claude Max · 62% left", state.model_groups.first().detail)

        val dreaming =
            MemoryForm.agent(
                MemorySettings(harness = "claude-code", model = "opus"),
                harnesses,
                AgentAccountRules.forMachine(providers, "box"),
            )
        assertTrue(dreaming.model_groups.isEmpty(), "memory keeps its separate account picker")
        assertEquals(3, dreaming.accounts.size)
    }
}
