package com.getdieter.core.selection

import com.getdieter.api.v1.EffortConfig
import com.getdieter.api.v1.EffortOption
import com.getdieter.api.v1.Harness
import com.getdieter.api.v1.HarnessAccountModels
import com.getdieter.api.v1.HarnessModel
import com.getdieter.api.v1.HarnessSelection
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue

/** A model without an effort setting (Haiku 4.5) offers only the provider's default. */
class NoEffortModelTest {
    private val harness =
        Harness(
            id = "claude-code",
            default_model = "opus",
            models = listOf(HarnessModel(id = "opus", name = "Opus 5.5")),
            effort =
                EffortConfig(
                    label = "Thinking",
                    options = listOf("low", "high", "max").map { EffortOption(id = it, name = it) },
                ),
            account_models =
                listOf(
                    HarnessAccountModels(
                        account_id = "pa_work",
                        models =
                            listOf(
                                HarnessModel(id = "opus", name = "Opus 5.5"),
                                HarnessModel(
                                    id = "claude-haiku-4-5-20251001",
                                    name = "Haiku 4.5",
                                    older = true,
                                    no_effort = true,
                                ),
                            ),
                    )
                ),
        )

    @Test
    fun noEffortModelsOfferNoEfforts() {
        val haiku = Selections.model(harness, "claude-haiku-4-5-20251001", "pa_work")
        assertTrue(Selections.efforts(harness, haiku).isEmpty())
        // A model without its own list still takes every harness effort.
        assertEquals(
            listOf("low", "high", "max"),
            Selections.efforts(harness, Selections.model(harness, "opus")),
        )
    }

    @Test
    fun aChosenEffortFallsBackToTheDefaultForANoEffortModel() {
        val validated =
            Selections.validated(
                HarnessSelection(
                    provider = "claude-code",
                    model = "claude-haiku-4-5-20251001",
                    effort = "high",
                    account_id = "pa_work",
                ),
                listOf(harness),
            )
        assertEquals(Selections.DEFAULT_EFFORT, validated.effort)
    }
}
