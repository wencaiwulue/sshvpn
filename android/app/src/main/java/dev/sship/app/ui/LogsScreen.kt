package dev.sship.app.ui

import android.content.Intent
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Text
import androidx.compose.material3.FilterChip
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.sship.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext

@Composable
fun LogsScreen() {
    val clipboard = LocalClipboardManager.current
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    var logs by remember { mutableStateOf("") }

    LaunchedEffect(lifecycleOwner) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                // GetLogs is a package-level Go function; gobind exposes it on
                // the generated Mobile class using lowerCamelCase. Keep the
                // locking/JNI/string-copy work off the UI dispatcher.
                val snapshot = withContext(Dispatchers.IO) { Mobile.getLogs() }
                logs = snapshot
                delay(2_000)
            }
        }
    }

    val levelNames = listOf("debug", "info", "warn", "error")
    var minLevel by remember { mutableIntStateOf(0) }

    // Filter by level: keep lines at or above the selected level. App-authored
    // lines (no level token) are always shown. Copy/Share use the same filter.
    fun filterLogs(raw: String): String = raw.lineSequence().filter { line ->
        val level = line.split(' ').getOrNull(1)?.lowercase()
        val idx = levelNames.indexOf(if (level == "warning") "warn" else level)
        idx < 0 || idx >= minLevel
    }.joinToString("\n")

    Column(Modifier.fillMaxSize().padding(16.dp)) {
        Row {
            levelNames.forEachIndexed { i, name ->
                FilterChip(
                    selected = minLevel == i,
                    onClick = {
                        minLevel = i
                        // Selection controls BOTH capture (via the Go-side
                        // logrus level) and display filtering, so picking
                        // info actually stops debug entries being emitted.
                        dev.sship.mobile.Mobile.setLogLevel(i)
                    },
                    label = { Text(name) },
                    modifier = Modifier.padding(end = 4.dp),
                )
            }
        }
        Row {
            TextButton(onClick = { clipboard.setText(AnnotatedString(filterLogs(logs))) }) {
                Text("Copy")
            }
            TextButton(onClick = {
                val share = Intent(Intent.ACTION_SEND).apply {
                    type = "text/plain"
                    putExtra(Intent.EXTRA_TEXT, filterLogs(logs))
                }
                context.startActivity(Intent.createChooser(share, "Share sship logs"))
            }) {
                Text("Share")
            }
        }
        Text(
            filterLogs(logs),
            fontSize = 11.sp,
            fontFamily = FontFamily.Monospace,
            modifier = Modifier.weight(1f).verticalScroll(rememberScrollState()),
        )
    }
}
