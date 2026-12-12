package com.getdieter.mobile.board

import com.getdieter.api.v1.Card
import com.getdieter.mobile.store.FakeMobileCore
import com.getdieter.mobile.store.MobileStore
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runTest

class CopyCardIdTest {
    @Test
    fun cardMenusCopyTheFullIdButStandaloneChatsDoNotOfferIt() = runTest {
        val store = MobileStore(FakeMobileCore(), StandardTestDispatcher(testScheduler))
        val id = "c_0123456789abcdef01234567"
        var copied = ""
        fun actions(card: Card) =
            cardMenuSections(store, card, copyId = { copied = it }).flatMap { it.actions }
        try {
            actions(Card(id = id)).single { it.title == "Copy Card ID" }.onClick()
            assertEquals(id, copied)
            assertFalse(actions(Card(id = id, scope = "chat")).any { it.title == "Copy Card ID" })
        } finally {
            store.close()
        }
    }
}
