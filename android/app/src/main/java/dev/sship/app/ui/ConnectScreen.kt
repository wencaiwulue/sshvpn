package dev.sship.app.ui

import android.app.Activity
import android.net.VpnService
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Stop
import androidx.compose.material3.Icon
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import dev.sship.app.VPN_CONSENT_GUIDANCE
import dev.sship.app.VpnController
import dev.sship.app.VpnState
import dev.sship.mobile.Mobile
import kotlinx.coroutines.delay
import org.json.JSONObject

@Composable
fun ConnectScreen() {
    val context = LocalContext.current
    val state by VpnController.state.collectAsStateWithLifecycle()
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    // ProfilesStore.load owns any first-profile fallback. Do not conceal a
    // missing selection with a second, potentially disagreeing policy here.
    val current = profiles.firstOrNull { it.id == currentId }
    // Activity-result delivery can outlive this composition. Persist the exact
    // requested profile so RESULT_OK still connects after activity recreation.
    var pendingProfileJson by rememberSaveable { mutableStateOf<String?>(null) }
    val pendingProfile = pendingProfileJson?.let { json ->
        runCatching { Profile.fromJson(JSONObject(json)) }.getOrNull()
    }

    val consentLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val approved = pendingProfile
        pendingProfileJson = null
        if (result.resultCode == Activity.RESULT_OK && approved != null) {
            VpnController.connect(context, approved)
        } else {
            Mobile.addLog("app: VPN consent denied")
            VpnController.update(VpnState.Failed(VPN_CONSENT_GUIDANCE))
        }
    }

    fun connectWithConsent(profile: Profile) {
        val consentIntent = VpnService.prepare(context)
        if (consentIntent == null) {
            // Consent was granted previously.
            VpnController.connect(context, profile)
        } else {
            // Keep the exact requested profile until Android returns a result.
            pendingProfileJson = profile.toJson().toString()
            consentLauncher.launch(consentIntent)
        }
    }

    Column(
        modifier = Modifier.fillMaxSize().padding(24.dp),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        val headline = when (val currentState = state) {
            is VpnState.Connected -> "${currentState.profileName} · connected"
            is VpnState.Connecting -> "Connecting ${currentState.profileName}…"
            is VpnState.Preparing -> "Preparing ${currentState.profileName}…"
            is VpnState.Reconnecting ->
                "Reconnecting ${currentState.profileName} (attempt ${currentState.attempt})…"
            is VpnState.Failed -> "Failed: ${currentState.reason}"
            VpnState.Disconnected -> "Disconnected"
        }
        Text(headline, fontSize = 18.sp)

        val connected = state as? VpnState.Connected
        var now by remember { mutableStateOf(System.currentTimeMillis()) }
        LaunchedEffect(connected) {
            if (connected != null) {
                while (true) {
                    now = System.currentTimeMillis()
                    delay(30_000)
                }
            }
        }
        connected?.let {
            val minutes = (now - it.since).coerceAtLeast(0) / 60_000
            Text("$minutes min", fontSize = 14.sp)
        }

        current?.let {
            Spacer(Modifier.height(12.dp))
            Text(
                "Profile: ${it.displayName}",
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        } ?: run {
            Spacer(Modifier.height(12.dp))
            Text(
                "Add a profile to connect.",
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                style = MaterialTheme.typography.bodyMedium,
            )
        }

        Spacer(Modifier.height(24.dp))
        when (state) {
            is VpnState.Connected,
            is VpnState.Connecting,
            is VpnState.Preparing,
            is VpnState.Reconnecting -> {
                Button(onClick = { VpnController.disconnect(context) }) {
                    Icon(
                        imageVector = Icons.Filled.Stop,
                        contentDescription = "Disconnect",
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text("Disconnect")
                }
            }
            VpnState.Disconnected,
            is VpnState.Failed -> {
                // The activity is foreground for button callbacks, so Android 12+
                // permits VpnController's startService call after consent.
                Button(
                    enabled = current != null && pendingProfile == null,
                    onClick = { current?.let(::connectWithConsent) },
                ) {
                    Icon(
                        imageVector = Icons.Filled.PlayArrow,
                        contentDescription = "Connect",
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(Modifier.width(8.dp))
                    Text("Connect")
                }
            }
        }

        if (state is VpnState.Failed) {
            Spacer(Modifier.height(16.dp))
            OutlinedButton(
                enabled = current != null && pendingProfile == null,
                onClick = { current?.let(::connectWithConsent) },
            ) {
                Text("Retry")
            }
        }
    }
}
