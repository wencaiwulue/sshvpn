package dev.sship.app.ui

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.weight
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.sship.mobile.Mobile
import kotlinx.coroutines.delay

@Composable
fun LogsScreen() {
    val clipboard = LocalClipboardManager.current
    var logs by remember { mutableStateOf("") }

    LaunchedEffect(Unit) {
        while (true) {
            // GetLogs is a package-level Go function; gobind exposes it on the
            // generated Mobile class using lowerCamelCase.
            logs = Mobile.getLogs()
            delay(2_000)
        }
    }

    Column(Modifier.fillMaxSize().padding(16.dp)) {
        Row {
            TextButton(onClick = { clipboard.setText(AnnotatedString(logs)) }) {
                Text("Copy")
            }
        }
        Text(
            logs,
            fontSize = 11.sp,
            fontFamily = FontFamily.Monospace,
            modifier = Modifier.weight(1f).verticalScroll(rememberScrollState()),
        )
    }
}
