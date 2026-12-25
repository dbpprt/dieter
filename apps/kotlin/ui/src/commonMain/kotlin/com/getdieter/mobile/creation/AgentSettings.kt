@file:OptIn(
    androidx.compose.material3.ExperimentalMaterial3Api::class,
    androidx.compose.foundation.layout.ExperimentalLayoutApi::class,
)

package com.getdieter.mobile.creation

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import com.getdieter.api.v1.ProviderOption
import com.getdieter.client.v1.*
import com.getdieter.mobile.design.*

/** Agent, model, effort and provider options as grouped rows with menus. */
@Composable
internal fun AgentSettings(
    agent: AgentControlsState?,
    separateAccount: Boolean = false,
    onChoice: (AgentChoice) -> Unit,
) {
    if (agent == null) {
        Row(Modifier.fillMaxWidth().padding(24.dp), horizontalArrangement = Arrangement.Center) {
            Spinner()
        }
        return
    }
    val selectedAccount = agent.selection?.account_id.orEmpty()
    val modelGroups =
        if (separateAccount) agent.model_groups.filter { it.account_id == selectedAccount }
        else agent.model_groups
    val standaloneAccounts = separateAccount && agent.model_groups.isNotEmpty()
    val rows =
        buildList<@Composable (Position) -> Unit> {
            add { position ->
                PickerRow(
                    "Agent",
                    agent.provider_label,
                    agent.providers.map { it.id to it.name },
                    agent.selection?.provider.orEmpty(),
                    agent.provider_enabled,
                    position,
                    Glyph.SPARKLES,
                ) {
                    onChoice(AgentChoice(provider = it))
                }
            }
            if (standaloneAccounts)
                add { position ->
                    GroupedPickerRow(
                        "Account",
                        agent.account_label,
                        emptyList(),
                        agent.provider_enabled,
                        position,
                        Glyph.KEY,
                        leading =
                            agent.model_groups.map { account ->
                                PickerChoice(
                                    account.account_id,
                                    account.label,
                                    if (account.ready) account.detail else account.reason,
                                    selected = account.account_id == selectedAccount,
                                    enabled = account.ready,
                                )
                            },
                    ) { _, account ->
                        onChoice(AgentChoice(account = account))
                    }
                }
            add { position ->
                if (modelGroups.isEmpty())
                    PickerRow(
                        "Model",
                        agent.model_label,
                        agent.models.map { it.id to it.name },
                        agent.selection?.model.orEmpty(),
                        agent.model_enabled,
                        position,
                        Glyph.CPU,
                    ) {
                        onChoice(AgentChoice(model = it))
                    }
                else
                    GroupedPickerRow(
                        "Model",
                        if (separateAccount) agent.model_label else modelTitle(agent),
                        pickerGroups(
                            modelGroups,
                            agent.selection?.model.orEmpty(),
                            selectedAccount,
                            agent.model_enabled,
                        ),
                        agent.model_enabled || (!separateAccount && agent.account_enabled),
                        position,
                        Glyph.CPU,
                    ) { account, model ->
                        onChoice(AgentChoice(model_account = AgentModelChoice(model, account)))
                    }
            }
            if (agent.effort_choices.isNotEmpty())
                add { position ->
                    PickerRow(
                        "Effort",
                        agent.effort_label,
                        agent.effort_choices.map { it.id to it.name },
                        agent.effort_value,
                        agent.effort_enabled,
                        position,
                        Glyph.BOLT,
                    ) {
                        onChoice(AgentChoice(effort = it))
                    }
                }
            // Single choices cannot be disabled, so an account that is not ready says why and
            // the core blocks sending with it (AgentControlsState.account_blocked).
            if (agent.model_groups.isEmpty() && agent.accounts.isNotEmpty())
                add { position ->
                    PickerRow(
                        "Account",
                        agent.account_label,
                        agent.accounts.map { it.id to it.label },
                        agent.selection?.account_id.orEmpty(),
                        agent.account_enabled,
                        position,
                        Glyph.KEY,
                        details =
                            agent.accounts.associate { account ->
                                account.id to
                                    listOf(
                                            if (account.is_default) "Default" else "",
                                            account.detail,
                                            account.reason,
                                        )
                                        .filter { it.isNotEmpty() }
                                        .joinToString(" · ")
                            },
                    ) {
                        onChoice(AgentChoice(account = it))
                    }
                }
            else if (!standaloneAccounts && agent.account_hint.isNotEmpty())
                add { position ->
                    ListRow(
                        "Account",
                        Modifier.testTag("agent-account-hint"),
                        position = position,
                        subtitle = agent.account_hint,
                        glyph = Glyph.KEY,
                        subtitleMaxLines = 3,
                    )
                }
        }
    if (agent.notice.isNotEmpty())
        Group(listOf(agent.notice), Modifier.padding(bottom = 12.dp)) { notice, position ->
            ListRow(
                notice,
                Modifier.testTag("agent-notice"),
                position = position,
                glyph = Glyph.WARNING,
                glyphTint = palette.warning,
                titleMaxLines = 4,
            )
        }
    Group(rows) { row, position -> row(position) }
    // Options whose choices explain themselves get a section of their own.
    val lists = agent.options.filter { agent.option_kinds[it.id] == LIST }
    for (option in lists) ChoiceListSection(agent, option, onChoice)
    val advisor = agent.advisor_model.isNotEmpty()
    val others = (if (advisor) listOf(ADVISOR) else emptyList()) + (agent.options - lists.toSet())
    var more by rememberSaveable(agent.selection?.provider) { mutableStateOf(false) }
    val advanced =
        if (agent.advanced_options.isEmpty()) emptyList()
        else listOf(MORE) + if (more) agent.advanced_options else emptyList()
    if (others.isNotEmpty() || advanced.isNotEmpty()) {
        SectionHeader("Options")
        Group(others + advanced) { option, position ->
            when {
                option === ADVISOR -> AdvisorRow(agent, position, onChoice)
                option === MORE ->
                    ListRow(
                        "More options",
                        Modifier.testTag("agent-more-options"),
                        position = position,
                        onClick = { more = !more },
                        trailing = {
                            Icon(
                                if (more) Glyph.CHEVRON_DOWN else Glyph.CHEVRON_RIGHT,
                                null,
                                tint = palette.secondaryLabel,
                                size = 16.dp,
                            )
                        },
                    )
                else -> OptionRow(agent, option, position, onChoice)
            }
        }
    }
}

/** An option whose choices explain themselves: a row per choice, the chosen one checked. */
@Composable
private fun ChoiceListSection(
    agent: AgentControlsState,
    option: ProviderOption,
    onChoice: (AgentChoice) -> Unit,
) {
    val value = agent.option_values[option.id].orEmpty()
    val enabled = agent.option_enabled[option.id] == true
    SectionHeader(option.name)
    Group(option.choices) { choice, position ->
        ListRow(
            choice.name.ifEmpty { choice.value_ },
            Modifier.testTag("option-${option.id}-${choice.value_}"),
            position = position,
            subtitle = choice.description.ifEmpty { null },
            subtitleMaxLines = 3,
            accessory = if (choice.value_ == value) Accessory.CHECK else Accessory.NONE,
            enabled = enabled,
            onClick = {
                if (choice.value_ != value)
                    onChoice(AgentChoice(option = AgentOptionChoice(option.id, choice.value_)))
            },
        )
    }
    if (option.description.isNotEmpty()) SectionFooter(option.description)
}

/** Oh My Pi's advisor: "Off", or a model of one of its accounts. */
@Composable
private fun AdvisorRow(
    agent: AgentControlsState,
    position: Position,
    onChoice: (AgentChoice) -> Unit,
) {
    GroupedPickerRow(
        "Advisor",
        agent.advisor_label,
        pickerGroups(agent.advisor_groups, agent.advisor_model, agent.advisor_account_id),
        agent.advisor_enabled,
        position,
        leading =
            listOf(
                PickerChoice(
                    OmpAdvisor.OFF,
                    "Off",
                    selected = agent.advisor_model == OmpAdvisor.OFF,
                )
            ),
    ) { account, model ->
        onChoice(AgentChoice(advisor = AgentModelChoice(model, account)))
    }
}

/** A provider option, edited as the core says: a switch, a choice, or text. */
@Composable
private fun OptionRow(
    agent: AgentControlsState,
    option: ProviderOption,
    position: Position,
    onChoice: (AgentChoice) -> Unit,
) {
    val value = agent.option_values[option.id].orEmpty()
    val enabled = agent.option_enabled[option.id] == true
    when (agent.option_kinds[option.id]) {
        AgentOptionKind.AGENT_OPTION_KIND_TOGGLE ->
            ListRow(
                option.name,
                position = position,
                subtitle = option.description.ifEmpty { null },
                subtitleMaxLines = 4,
                enabled = enabled,
                trailing = {
                    DSwitch(
                        agent.option_on[option.id] == true,
                        {
                            onChoice(
                                AgentChoice(option = AgentOptionChoice(option.id, it.toString()))
                            )
                        },
                        enabled = enabled,
                    )
                },
            )
        AgentOptionKind.AGENT_OPTION_KIND_CHOICE,
        LIST ->
            PickerRow(
                option.name,
                option.choices.firstOrNull { it.value_ == value }?.name?.ifEmpty { value } ?: value,
                option.choices.map { it.value_ to it.name.ifEmpty { it.value_ } },
                value,
                enabled,
                position,
                details = option.choices.associate { it.value_ to it.description },
                subtitle = option.description.ifEmpty { null },
            ) {
                onChoice(AgentChoice(option = AgentOptionChoice(option.id, it)))
            }
        else -> {
            // The field keeps what is typed while it has focus: the core's value
            // arrives after each keystroke and would overwrite faster typing.
            var text by remember(option.id) { mutableStateOf(value) }
            var editing by remember(option.id) { mutableStateOf(false) }
            LaunchedEffect(value, editing) { if (!editing) text = value }
            GroupItem(position) {
                Column(Modifier.padding(horizontal = 16.dp, vertical = 10.dp)) {
                    Text(option.name, style = type.footnote, color = palette.secondaryLabel)
                    Box(Modifier.fillMaxWidth().padding(top = 4.dp)) {
                        if (text.isEmpty() && option.placeholder.isNotEmpty())
                            Text(
                                option.placeholder,
                                style = type.body,
                                color = palette.tertiaryLabel,
                            )
                        BasicTextField(
                            text,
                            {
                                text = it
                                onChoice(AgentChoice(option = AgentOptionChoice(option.id, it)))
                            },
                            Modifier.fillMaxWidth()
                                .onFocusChanged { editing = it.isFocused }
                                .testTag("option-${option.id}"),
                            enabled = enabled,
                            singleLine = true,
                            textStyle = type.body.copy(color = palette.label),
                            cursorBrush = SolidColor(palette.info),
                        )
                    }
                    if (option.description.isNotEmpty())
                        Text(
                            option.description,
                            Modifier.padding(top = 6.dp),
                            style = type.footnote,
                            color = palette.secondaryLabel,
                        )
                }
            }
        }
    }
}

/** Choices listed in place (AgentOptionKind.AGENT_OPTION_KIND_CHOICE_LIST). */
private val LIST = AgentOptionKind.AGENT_OPTION_KIND_CHOICE_LIST

/** The "More options" row's place among the option rows. */
private val MORE = ProviderOption(id = "more-options")

/** The advisor row's place among the option rows. */
private val ADVISOR = ProviderOption(id = "advisor")

/** Oh My Pi's advisor model that turns it off (AgentControlsState.advisor_model). */
private object OmpAdvisor {
    const val OFF = "off"
}

/** The model alone while one account is offered (the picker names it), else "Work · Opus 5.5". */
internal fun modelTitle(agent: AgentControlsState): String =
    if (agent.model_groups.size > 1) "${agent.account_label} · ${agent.model_label}"
    else agent.model_label

/**
 * [groups] as a grouped picker shows them: a section per account (its plan and usage left, or why
 * it cannot run here), its earlier versions folded under "Older models". The [model] of [account]
 * is checked; while the model may not change ([modelEnabled] false), only it stays pickable.
 */
private fun pickerGroups(
    groups: List<AgentModelGroup>,
    model: String,
    account: String,
    modelEnabled: Boolean = true,
): List<PickerGroup> = groups.map { group ->
    fun choice(item: AgentPickerItem) =
        PickerChoice(
            item.id,
            item.name,
            item.detail,
            selected = item.id == model && group.account_id == account,
            enabled = group.ready && (modelEnabled || item.id == model),
        )
    PickerGroup(
        key = group.account_id,
        title = group.label,
        subtitle = if (group.ready) group.detail else group.reason,
        choices = group.models.map(::choice),
        folded = group.older_models.map(::choice),
        foldedTitle = "Older models",
        note = group.note,
    )
}
