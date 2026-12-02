package dev.sship.app

import android.app.Service
import android.content.Intent
import kotlinx.coroutines.flow.filterIsInstance
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class SshipVpnServiceTest {
    @After
    fun tearDown() {
        VpnController.update(VpnState.Disconnected)
    }

    @Test
    fun malformedConnectIntentTransitionsToFailedInsteadOfThrowing() = runBlocking {
        val controller = Robolectric.buildService(SshipVpnService::class.java).create()
        try {
            val intent = Intent(SshipVpnService.ACTION_CONNECT)
                .putExtra(SshipVpnService.EXTRA_PROFILE, "{not-json")

            val startResult = controller.get().onStartCommand(intent, 0, 1)

            assertEquals(Service.START_NOT_STICKY, startResult)
            val failed = withTimeout(5_000) {
                VpnController.state.filterIsInstance<VpnState.Failed>().first()
            }
            assertTrue(failed.reason.contains("Invalid profile", ignoreCase = true))
        } finally {
            controller.destroy()
        }
    }

    @Test
    fun tofuGenerationConflictsArePermanentAndActionable() {
        val service = SshipVpnService()
        val changed = ProfileGenerationMismatchException("profile-id")
        val deleted = ProfileNotFoundException("profile-id")

        assertFalse(service.isRetriable(changed))
        assertFalse(service.isRetriable(deleted))
        assertTrue(service.humanReason(changed).contains("reconnect", ignoreCase = true))
        assertTrue(service.humanReason(deleted).contains("reconnect", ignoreCase = true))
    }
}
