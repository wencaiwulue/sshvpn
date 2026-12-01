package dev.sship.app

import android.content.Context
import android.content.Intent
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

internal const val VPN_CONSENT_GUIDANCE =
    "VPN permission denied — open Android Settings → Network → VPN and allow sship"

sealed interface VpnState {
    data object Disconnected : VpnState
    data class Preparing(val profileName: String) : VpnState
    data class Connecting(val profileName: String) : VpnState
    data class Connected(val profileName: String, val since: Long) : VpnState
    data class Reconnecting(val profileName: String, val attempt: Int) : VpnState
    data class Failed(val reason: String) : VpnState
}

object VpnController {
    private val _state = MutableStateFlow<VpnState>(VpnState.Disconnected)
    val state: StateFlow<VpnState> = _state

    internal fun update(s: VpnState) { _state.value = s }

    fun connect(ctx: Context, profile: Profile) {
        ctx.startService(
            Intent(ctx, SshipVpnService::class.java)
                .setAction(SshipVpnService.ACTION_CONNECT)
                .putExtra(SshipVpnService.EXTRA_PROFILE, profile.toJson().toString())
        )
    }

    fun disconnect(ctx: Context) {
        ctx.startService(Intent(ctx, SshipVpnService::class.java).setAction(SshipVpnService.ACTION_DISCONNECT))
    }
}
