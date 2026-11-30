package com.getdieter.core.selection

import com.getdieter.api.v1.Harness
import com.getdieter.api.v1.HarnessModel
import com.getdieter.client.v1.AgentModelGroup
import com.getdieter.client.v1.AgentPickerItem
import com.getdieter.core.providers.AccountChoice
import com.getdieter.core.providers.OmpAccounts
import com.getdieter.core.providers.ProviderKinds
import com.getdieter.core.providers.ProviderUsages

/** One provider account's models in a model picker, as the agent's machine lists them. */
data class ModelGroup(
    /** [ProviderKinds.CLAUDE] or [ProviderKinds.CHATGPT]. */
    val provider: String,
    val account: AccountChoice,
    /** Current models, in the provider's order. */
    val models: List<HarnessModel>,
    /** Earlier versions, which pickers fold under "Older models". */
    val older: List<HarnessModel>,
    /** The account's own list could not be refreshed; these are the last models it listed. */
    val stale: Boolean = false,
    /** The model the provider recommends for the account; empty when it names none. */
    val defaultModel: String = "",
) {
    fun model(id: String): HarnessModel? =
        models.firstOrNull { it.id == id } ?: older.firstOrNull { it.id == id }

    fun offers(id: String): Boolean = model(id) != null
}

/** The model picker grouped by provider account, for agents with accounts. */
object ModelGroups {
    const val STALE_NOTE = "Model list may be out of date"

    /** Shown on a selection the account's list does not hold, so the picker still marks it. */
    const val NOT_OFFERED = "Not offered by this account"

    /**
     * [account]'s group on [harness]: the account's own list on the machine, else the harness's
     * models (Oh My Pi's of [provider] only, by their selector's prefix).
     */
    fun of(harness: Harness, provider: String, account: AccountChoice): ModelGroup {
        val listed = Selections.accountModels(harness, account.id)
        val models =
            listed?.models
                ?: harness.models.filter {
                    harness.id != OmpAccounts.HARNESS || OmpAccounts.provider(it.id) == provider
                }
        return ModelGroup(
            provider = provider,
            account = account,
            models = models.filterNot { it.older },
            older = models.filter { it.older },
            stale = listed?.stale == true,
            defaultModel =
                listed?.default_model?.takeIf { id -> models.any { it.id == id } }.orEmpty(),
        )
    }

    /** "Claude Max · 62% left": the plan and the usage left, leaving out what is unknown. */
    fun detail(provider: String, account: AccountChoice): String {
        val plan = ProviderKinds.planName(account.plan)
        val name = ProviderKinds.name(provider)
        val planText =
            when {
                plan.isEmpty() -> ""
                plan.startsWith(name, ignoreCase = true) -> plan
                else -> "$name $plan"
            }
        return listOf(planText, ProviderUsages.leftText(account.remaining))
            .filter { it.isNotEmpty() }
            .joinToString(" · ")
    }

    /**
     * [group] as pickers show it. [selected] is the model the picker selects while this is its
     * account's group: when the account does not list it, it is shown after the current models as
     * [selectedName], marked [NOT_OFFERED].
     */
    fun state(group: ModelGroup, selected: String?, selectedName: String): AgentModelGroup {
        val missing =
            selected
                ?.takeIf { it.isNotEmpty() && !group.offers(it) }
                ?.let { AgentPickerItem(it, selectedName.ifEmpty { it }, NOT_OFFERED) }
        return AgentModelGroup(
            account_id = group.account.id,
            label = group.account.label,
            detail = detail(group.provider, group.account),
            ready = group.account.ready,
            reason = group.account.readiness.reason,
            is_default = group.account.isDefault,
            models = group.models.map(::item) + listOfNotNull(missing),
            older_models = group.older.map(::item),
            note = if (group.stale) STALE_NOTE else "",
        )
    }

    /** A model as pickers list it: its name (else ID) and its provider's description. */
    fun item(model: HarnessModel): AgentPickerItem =
        AgentPickerItem(model.id, model.name.ifEmpty { model.id }, model.description)
}
