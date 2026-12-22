package com.getdieter.core.selection

import com.getdieter.api.v1.Card
import com.getdieter.api.v1.EffortOption
import com.getdieter.api.v1.Harness
import com.getdieter.api.v1.HarnessModel
import com.getdieter.api.v1.HarnessSelection
import com.getdieter.api.v1.ProviderOption
import com.getdieter.core.composition.Creation
import com.getdieter.core.providers.AccountChoice
import com.getdieter.core.providers.AgentAccounts
import com.getdieter.core.providers.OmpAccounts
import com.getdieter.core.providers.ProviderKinds

/**
 * The agent pickers of a composer or a new-conversation editor: what is selected, what may change,
 * and the next selection for each choice.
 */
data class AgentControls(
    val selection: HarnessSelection,
    val harnesses: List<Harness>,
    /** A started conversation fixes its provider; model and effort follow the harness's rules. */
    val locked: Boolean = false,
    val enabled: Boolean = true,
    /** Provider accounts judged on the machine that runs the agent. */
    val accounts: AgentAccounts = AgentAccounts(),
) {
    val harness: Harness?
        get() = Selections.harness(harnesses, selection.provider)

    /** The selected model, as the account a send uses lists it, else as the catalog does. */
    val model: HarnessModel?
        get() = harness?.let { Selections.model(it, selection.model, account?.id.orEmpty()) }

    val providerEnabled: Boolean
        get() = enabled && !locked

    val modelEnabled: Boolean
        get() = enabled && Selections.canChange(harness, Selections.MODEL_SELECTION, locked)

    val effortEnabled: Boolean
        get() = enabled && Selections.canChange(harness, Selections.EFFORT_SELECTION, locked)

    val providerLabel: String
        get() = harness?.name?.ifEmpty { null } ?: selection.provider.ifEmpty { "Agent" }

    val modelLabel: String
        get() = model?.name?.ifEmpty { null } ?: selection.model.ifEmpty { "Default model" }

    /**
     * Efforts the selected model accepts ([Selections.efforts]), named by the harness, else by
     * their capitalized ID.
     */
    val efforts: List<EffortOption>
        get() {
            val harness = harness ?: return emptyList()
            val named = harness.effort?.options.orEmpty()
            return Selections.efforts(harness, model).map { id ->
                named.firstOrNull { it.id == id } ?: EffortOption(id = id, name = capitalized(id))
            }
        }

    /**
     * The effort picker's entries: "Default" (the provider's own, [Selections.DEFAULT_EFFORT])
     * first, then [efforts].
     */
    val effortChoices: List<EffortOption>
        get() = listOf(EffortOption(id = Selections.DEFAULT_EFFORT, name = "Default")) + efforts

    /** The effort picker's selected entry: the chosen effort, else [Selections.DEFAULT_EFFORT]. */
    val effortValue: String
        get() = selection.effort.ifEmpty { Selections.DEFAULT_EFFORT }

    /** The provider's fast-mode toggle, when the selected model has one. */
    val fastOptionId: String?
        get() = options.firstOrNull { it.id == Creation.FAST_MODE }?.id

    /** The provider's fast mode option applies and is on. */
    val fastMode: Boolean
        get() = fastOptionId != null && Selections.isOn(optionValues[Creation.FAST_MODE].orEmpty())

    /**
     * "Default" for the explicit default, else the effort's name, else the model's default effort.
     */
    val effortLabel: String
        get() {
            if (selection.effort == Selections.DEFAULT_EFFORT) return "Default"
            val shown = selection.effort.ifEmpty { model?.default_effort.orEmpty() }
            return efforts.firstOrNull { it.id == shown }?.name
                ?: capitalized(shown).ifEmpty { "Default" }
        }

    /** Options that apply to the selected model. */
    val options: List<ProviderOption>
        get() = Selections.options(harness, selection.model)

    fun optionEnabled(option: ProviderOption): Boolean =
        enabled && Selections.optionEnabled(option, locked)

    fun optionValue(option: ProviderOption): String =
        selection.provider_options[option.id] ?: option.default_value

    /** Every applicable option's value: the chosen one, else its default. */
    val optionValues: Map<String, String>
        get() = options.associate { it.id to optionValue(it) }

    /**
     * The provider whose accounts the selected agent runs on; Oh My Pi follows its model's
     * provider. Null for agents without accounts.
     */
    val providerKind: String?
        get() =
            ProviderKinds.forSelection(
                selection.provider,
                selection.model.ifEmpty { harness?.default_model.orEmpty() },
            )

    private val omp: Boolean
        get() = selection.provider == OmpAccounts.HARNESS

    /** [provider]'s accounts the selected agent may run on: Oh My Pi only uses some. */
    private fun usableAccounts(provider: String?): List<AccountChoice> {
        provider ?: return emptyList()
        val listed = accounts.byProvider[provider].orEmpty()
        return if (omp) listed.filter { OmpAccounts.usable(provider, it) } else listed
    }

    /** The selected agent's provider accounts; none for agents without accounts. */
    val accountOptions: List<AccountChoice>
        get() = usableAccounts(providerKind)

    /**
     * Why Oh My Pi has no account to offer for its model's provider, e.g. "Allow Oh My Pi to use a
     * Claude login in Settings › Providers."; null when it has one, and for other agents.
     */
    val accountHint: String?
        get() {
            val provider = providerKind?.takeIf { omp } ?: return null
            if (accountOptions.isNotEmpty()) return null
            return OmpAccounts.missing(
                provider,
                accounts.byProvider[provider].orEmpty().isNotEmpty(),
            )
        }

    /** A chosen account that is no longer listed; sending with it would fail. */
    val missingAccount: String?
        get() =
            selection.account_id.takeIf { id ->
                id.isNotEmpty() &&
                    accountOptions.isNotEmpty() &&
                    accountOptions.none { it.id == id }
            }

    /**
     * The account a send uses, as the daemon resolves it: the chosen one, else the conversation's
     * last, else the provider default, else the only one signed in on the machine.
     */
    val account: AccountChoice?
        get() {
            val options = accountOptions
            if (options.isEmpty() || missingAccount != null) return null
            return options.firstOrNull { it.id == selection.account_id }
                ?: options.firstOrNull { it.id == accounts.last }
                ?: options.firstOrNull { it.isDefault }
                ?: options.filter { it.ready }.singleOrNull()
        }

    /** Accounts may change between turns, so only agents without any disable the picker. */
    val accountEnabled: Boolean
        get() = enabled && accountOptions.isNotEmpty()

    val accountLabel: String
        get() = account?.label ?: "Default account"

    /**
     * The account a send uses cannot run on the machine, or Oh My Pi has none it may use (judged
     * once any provider account is known); the composer blocks sending.
     */
    val accountBlocked: Boolean
        get() =
            missingAccount != null ||
                account?.ready == false ||
                (accountHint != null && accounts.byProvider.isNotEmpty())

    /**
     * The model picker grouped by provider account: each account the agent may run on (Oh My Pi:
     * Claude's, then ChatGPT's; the default first within a provider) with the models it offers on
     * the machine. Empty for agents without accounts and while no account is known.
     */
    val modelGroups: List<ModelGroup>
        get() {
            val harness = harness ?: return emptyList()
            val providers =
                if (omp) ProviderKinds.ALL
                else listOfNotNull(ProviderKinds.forHarness(selection.provider))
            return providers.flatMap { provider ->
                groups(harness, provider, usableAccounts(provider))
            }
        }

    private fun groups(
        harness: Harness,
        provider: String,
        accounts: List<AccountChoice>,
    ): List<ModelGroup> =
        accounts.sortedBy { !it.isDefault }.map { ModelGroups.of(harness, provider, it) }

    /** The group of the account a send uses. */
    val selectedGroup: ModelGroup?
        get() = account?.let { chosen -> modelGroups.firstOrNull { it.account.id == chosen.id } }

    /** Oh My Pi's advisor model option, when it applies to the selected model. */
    private val advisorOption: ProviderOption?
        get() = if (!omp) null else options.firstOrNull { it.id == OmpAccounts.ADVISOR_MODEL }

    /**
     * Oh My Pi's advisor model, [OmpAccounts.ADVISOR_OFF] when it has none; "" for other agents.
     */
    val advisorModel: String
        get() = advisorOption?.let(::optionValue).orEmpty()

    /** Oh My Pi's advisor provider while the advisor is on; null otherwise. */
    private val advisorKind: String?
        get() = OmpAccounts.advisorProvider(advisorModel)

    /**
     * Oh My Pi's advisor runs on an account of its own: it is on and uses the other provider. With
     * the model's provider it shares the conversation's account (Oh My Pi holds one credential per
     * provider).
     */
    val advisorAccountApplies: Boolean
        get() =
            advisorKind.let { it != null && it != providerKind } &&
                options.any { it.id == OmpAccounts.ADVISOR_ACCOUNT }

    /** The accounts the advisor may run on while [advisorAccountApplies]. */
    val advisorAccountOptions: List<AccountChoice>
        get() = if (advisorAccountApplies) usableAccounts(advisorKind) else emptyList()

    /** The advisor account chosen, while it is one of [advisorAccountOptions]; else "". */
    private val chosenAdvisorAccount: String
        get() =
            selection.provider_options[OmpAccounts.ADVISOR_ACCOUNT]
                ?.takeIf { id -> id.isNotEmpty() && advisorAccountOptions.any { it.id == id } }
                .orEmpty()

    /**
     * The advisor's own account while [advisorAccountApplies]: the chosen one, else its provider's
     * default, else the only one signed in on the machine.
     */
    private val ownAdvisorAccount: AccountChoice?
        get() {
            val options = advisorAccountOptions
            return options.firstOrNull { it.id == chosenAdvisorAccount }
                ?: options.firstOrNull { it.isDefault }
                ?: options.filter { it.ready }.singleOrNull()
        }

    /**
     * The account the advisor runs on: the conversation's while both use one provider, else
     * [ownAdvisorAccount]; null while it is off.
     */
    val advisorAccount: AccountChoice?
        get() =
            when (advisorKind) {
                null -> null
                providerKind -> account
                else -> ownAdvisorAccount
            }

    /**
     * The advisor picker's groups: the conversation's account for its own provider (the advisor
     * shares it), and every usable account of the other provider. Empty for other agents.
     */
    val advisorGroups: List<ModelGroup>
        get() {
            advisorOption ?: return emptyList()
            val harness = harness ?: return emptyList()
            return ProviderKinds.ALL.flatMap { provider ->
                val shared = account?.takeIf { provider == providerKind }
                groups(harness, provider, shared?.let(::listOf) ?: usableAccounts(provider))
            }
        }

    /** The advisor's model name: its account's, else the catalog's, else its ID. */
    val advisorModelName: String
        get() {
            val id = advisorModel
            val listed = harness?.let { Selections.model(it, id, advisorAccount?.id.orEmpty()) }
            return listed?.name?.ifEmpty { null }
                ?: advisorOption?.choices?.firstOrNull { it.value_ == id }?.name?.ifEmpty { null }
                ?: id
        }

    /** "Off", or the advisor's model and account: "Opus 5.5 · Work"; "" for other agents. */
    val advisorLabel: String
        get() =
            when {
                advisorOption == null -> ""
                advisorModel.isEmpty() || advisorModel == OmpAccounts.ADVISOR_OFF -> "Off"
                else -> listOfNotNull(advisorModelName, advisorAccount?.label).joinToString(" · ")
            }

    /** The advisor may change now. */
    val advisorEnabled: Boolean
        get() = enabled && advisorOption?.let(::optionEnabled) == true

    /**
     * [options] as the generic option pickers show them: those whose show_when holds. Oh My Pi's
     * advisor model and account have their own picker ([advisorGroups]); its thinking shows only
     * while the advisor is on.
     */
    val shownOptions: List<ProviderOption>
        get() =
            Selections.visible(
                if (!omp) options
                else
                    options.filter { option ->
                        when (option.id) {
                            OmpAccounts.ADVISOR_MODEL,
                            OmpAccounts.ADVISOR_ACCOUNT -> false
                            OmpAccounts.ADVISOR_EFFORT -> advisorKind != null
                            else -> true
                        }
                    },
                ::optionValue,
            )

    /**
     * [selection] as a send or creation names it. Oh My Pi names an account the daemons would not
     * fall back to (its provider's default may be one it cannot use), and names its advisor's
     * account only while the advisor runs on one of its own; other agents send it as chosen.
     */
    val settledSelection: HarnessSelection
        get() {
            if (!omp) return selection
            val accountId =
                selection.account_id.ifEmpty { account?.takeIf { !it.isDefault }?.id.orEmpty() }
            val advisor =
                ownAdvisorAccount
                    ?.takeIf { it.id == chosenAdvisorAccount || !it.isDefault }
                    ?.id
                    .orEmpty()
            val options = selection.provider_options
            return selection.copy(
                account_id = accountId,
                provider_options =
                    if (advisor.isEmpty() && OmpAccounts.ADVISOR_ACCOUNT !in options) options
                    else options + (OmpAccounts.ADVISOR_ACCOUNT to advisor),
            )
        }

    private fun settled(next: HarnessSelection): HarnessSelection =
        copy(selection = next).settledSelection

    fun choosingAccount(id: String): HarnessSelection = settled(selection.copy(account_id = id))

    /**
     * Another agent starts from its defaults. When the account it would run on does not offer the
     * agent's default model, it starts on the model that account recommends.
     */
    fun choosingProvider(next: Harness): HarnessSelection {
        val start = copy(selection = Selections.selectingProvider(next))
        val group = start.selectedGroup
        val recommended =
            group?.defaultModel?.takeIf { it.isNotEmpty() && !group.offers(start.selection.model) }
                ?: return start.settledSelection
        return settled(Selections.selectingModel(start.selection, next, recommended))
    }

    /**
     * A model of an account's group ([modelGroups]): the account too, and the model's default
     * effort (unless the effort may not change now) and options as [choosingModel]. Oh My Pi's
     * provider follows the account. The same model on another account keeps the effort.
     */
    fun choosingModelOn(model: String, accountId: String): HarnessSelection {
        if (model == selection.model) return choosingAccount(accountId)
        val harness = harness
        val effort =
            when {
                !Selections.canChange(harness, Selections.EFFORT_SELECTION, locked) ->
                    selection.effort
                harness != null ->
                    Selections.defaultEffort(harness, Selections.model(harness, model, accountId))
                else -> Selections.DEFAULT_EFFORT
            }
        return settled(
            selection.copy(
                model = model,
                effort = effort,
                provider_options =
                    Selections.normalizedOptions(harness, model, selection.provider_options),
                account_id = accountId,
            )
        )
    }

    /**
     * Oh My Pi's advisor: [model] on [accountId], or [OmpAccounts.ADVISOR_OFF]. The advisor names
     * an account only on the other provider; with the conversation's it shares that account.
     */
    fun choosingAdvisor(model: String, accountId: String): HarnessSelection {
        val kind = OmpAccounts.advisorProvider(model)
        val own = if (kind == null || kind == providerKind) "" else accountId
        val account =
            if (options.any { it.id == OmpAccounts.ADVISOR_ACCOUNT })
                mapOf(OmpAccounts.ADVISOR_ACCOUNT to own)
            else emptyMap()
        return settled(
            selection.copy(
                provider_options =
                    selection.provider_options + (OmpAccounts.ADVISOR_MODEL to model) + account
            )
        )
    }

    /**
     * Another model: its default effort, unless the effort may not change now. Oh My Pi moving to
     * the other provider's models moves to that provider's account.
     */
    fun choosingModel(id: String): HarnessSelection {
        val next =
            Selections.selectingModel(
                selection,
                harness,
                id,
                keepEffort = !Selections.canChange(harness, Selections.EFFORT_SELECTION, locked),
            )
        val moved = omp && ProviderKinds.forSelection(next.provider, next.model) != providerKind
        return settled(if (moved) next.copy(account_id = "") else next)
    }

    fun choosingEffort(id: String): HarnessSelection = selection.copy(effort = id)

    fun settingOption(id: String, value: String): HarnessSelection =
        settled(selection.copy(provider_options = selection.provider_options + (id to value)))

    companion object {
        /**
         * A conversation's composer: the draft's choice, else the card's agent; locked once the
         * conversation started.
         */
        fun forConversation(
            draft: HarnessSelection?,
            card: Card?,
            harnesses: List<Harness>,
            enabled: Boolean = true,
            accounts: AgentAccounts = AgentAccounts(),
        ): AgentControls =
            AgentControls(
                Selections.filled(draft, card, harnesses),
                harnesses,
                locked = card != null && Selections.locked(card),
                enabled = enabled,
                accounts = accounts,
            )

        /**
         * The composer of [card] as the client contract shows it: [draft] while it differs from the
         * card's agent ([Selections.pending]), else the card's agent; locked once the conversation
         * started or has [hasMessages].
         */
        fun forComposer(
            draft: HarnessSelection?,
            card: Card,
            harnesses: List<Harness>,
            hasMessages: Boolean = false,
            accounts: AgentAccounts = AgentAccounts(),
        ): AgentControls =
            AgentControls(
                Selections.filled(Selections.pending(draft, card, harnesses), card, harnesses),
                harnesses,
                locked = Selections.locked(card, hasMessages),
                accounts = accounts,
            )

        private fun capitalized(id: String): String = id.replaceFirstChar { it.uppercaseChar() }
    }
}
