package dev.sship.app.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.weight
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.sship.app.ProfilesStore
import dev.sship.app.VpnController
import dev.sship.app.VpnState

@Composable
fun ConnectScreen() {
    val context = LocalContext.current
    val state by VpnController.state.collectAsState()
    val profiles by ProfilesStore.profiles.collectAsState()
    val currentId by ProfilesStore.currentId.collectAsState()
    val current = profiles.firstOrNull { it.id == currentId } ?: profiles.firstOrNull()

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

        (state as? VpnState.Connected)?.let { connected ->
            val minutes = (System.currentTimeMillis() - connected.since) / 60_000
            Text("$minutes min", fontSize = 14.sp)
        }

        current?.let {
            Spacer(Modifier.height(12.dp))
            Text(
                "Profile: ${it.name}",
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
                    Text("Disconnect")
                }
            }
            else -> {
                // The activity is foreground for button callbacks, so Android 12+
                // permits VpnController's startService call.
                Button(
                    enabled = current != null,
                    onClick = { current?.let { VpnController.connect(context, it) } },
                ) {
                    Text("Connect")
                }
            }
        }

        if (state is VpnState.Failed) {
            Spacer(Modifier.height(16.dp))
            OutlinedButton(
                enabled = current != null,
                onClick = { current?.let { VpnController.connect(context, it) } },
            ) {
                Text("Retry")
            }
        }
    }
}
