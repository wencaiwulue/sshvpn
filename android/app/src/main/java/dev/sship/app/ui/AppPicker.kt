package dev.sship.app.ui

import android.content.pm.ApplicationInfo
import android.content.pm.PackageManager
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp

// AppPicker lists installed applications with a search box and checkboxes.
// Selected packages are excluded from the VPN via addDisallowedApplication,
// so banking apps and others that refuse to work behind a VPN interface
// bypass it entirely (no per-app routing changes needed).
@Composable
fun AppPicker(
    initiallySelected: Set<String>,
    onChange: (Set<String>) -> Unit,
) {
    val context = LocalContext.current
    val pm = context.packageManager

    val apps = remember {
        pm.getInstalledApplications(PackageManager.GET_META_DATA)
            .filter { it.packageName != context.packageName }
            .sortedBy { pm.getApplicationLabel(it).toString().lowercase() }
    }
    var query by remember { mutableStateOf("") }
    var selected by remember { mutableStateOf(initiallySelected) }

    val filtered = remember(query) {
        if (query.isBlank()) apps else apps.filter {
            pm.getApplicationLabel(it).toString().contains(query, ignoreCase = true) ||
                it.packageName.contains(query, ignoreCase = true)
        }
    }

    Column {
        OutlinedTextField(
            value = query,
            onValueChange = { query = it },
            label = { Text("Search apps") },
            modifier = Modifier.fillMaxWidth(),
        )
        LazyColumn(modifier = Modifier.heightIn(max = 320.dp)) {
            items(filtered, key = { it.packageName }) { app ->
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable {
                            selected = if (app.packageName in selected) {
                                selected - app.packageName
                            } else {
                                selected + app.packageName
                            }
                            onChange(selected)
                        }
                        .padding(vertical = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Checkbox(
                        checked = app.packageName in selected,
                        onCheckedChange = null, // row click handles toggling
                    )
                    Text(pm.getApplicationLabel(app).toString())
                }
            }
        }
    }
}
