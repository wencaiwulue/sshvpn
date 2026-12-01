package dev.sship.app.ui

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.FilterChip
import androidx.compose.material3.ListItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import kotlinx.coroutines.launch
import java.io.File
import java.io.IOException

@Composable
fun ProfilesScreen() {
    val context = LocalContext.current
    val profiles by ProfilesStore.profiles.collectAsState()
    val currentId by ProfilesStore.currentId.collectAsState()
    val scope = rememberCoroutineScope()
    var editing by remember { mutableStateOf<Profile?>(null) }

    Column(Modifier.fillMaxSize().padding(16.dp)) {
        LazyColumn(Modifier.weight(1f)) {
            items(profiles, key = { it.id }) { profile ->
                ListItem(
                    headlineContent = { Text(profile.name) },
                    supportingContent = { Text("${profile.user}@${profile.addr}") },
                    leadingContent = {
                        RadioButton(
                            selected = profile.id == currentId,
                            onClick = {
                                scope.launch { ProfilesStore.setCurrent(context, profile.id) }
                            },
                        )
                    },
                    trailingContent = {
                        Row {
                            TextButton(onClick = { editing = profile }) { Text("Edit") }
                            TextButton(
                                onClick = {
                                    scope.launch { ProfilesStore.delete(context, profile.id) }
                                },
                            ) {
                                Text("Delete")
                            }
                        }
                    },
                )
            }
        }
        Button(
            onClick = { editing = Profile(name = "", addr = "", user = "") },
            modifier = Modifier.fillMaxWidth(),
        ) {
            Text("Add profile")
        }
    }

    editing?.let { profile ->
        ProfileEditor(
            initial = profile,
            onDismiss = { editing = null },
            onSave = { updated ->
                scope.launch {
                    if (profiles.any { it.id == updated.id }) {
                        ProfilesStore.update(context, updated)
                    } else {
                        ProfilesStore.add(context, updated)
                    }
                    editing = null
                }
            },
        )
    }
}

@Composable
fun ProfileEditor(initial: Profile, onDismiss: () -> Unit, onSave: (Profile) -> Unit) {
    val context = LocalContext.current
    var name by remember(initial.id) { mutableStateOf(initial.name) }
    var addr by remember(initial.id) { mutableStateOf(initial.addr) }
    var user by remember(initial.id) { mutableStateOf(initial.user) }
    var password by remember(initial.id) { mutableStateOf(initial.password) }
    var keyfilePath by remember(initial.id) { mutableStateOf(initial.keyfilePath) }
    var mode by remember(initial.id) { mutableStateOf(initial.mode) }
    var pac by remember(initial.id) { mutableStateOf(initial.pac) }
    var keyImportError by remember(initial.id) { mutableStateOf<String?>(null) }

    val keyPicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        try {
            // The Go engine reads plain paths, so copy the SAF document into
            // app-private storage instead of retaining the content URI.
            val dest = File(context.filesDir, "keys/${System.currentTimeMillis()}_key")
            dest.parentFile?.mkdirs()
            val input = context.contentResolver.openInputStream(uri)
                ?: throw IOException("Cannot open selected key file")
            input.use { source ->
                dest.outputStream().use { source.copyTo(it) }
            }
            keyfilePath = dest.absolutePath
            keyImportError = null
        } catch (e: Exception) {
            keyImportError = e.message ?: "Could not import key file"
        }
    }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(if (initial.name.isEmpty()) "New profile" else "Edit profile") },
        text = {
            Column(
                modifier = Modifier.verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(name, { name = it }, label = { Text("Name") })
                OutlinedTextField(addr, { addr = it }, label = { Text("SSH address (host:22)") })
                OutlinedTextField(user, { user = it }, label = { Text("User") })
                OutlinedTextField(
                    password,
                    { password = it },
                    label = { Text("Password") },
                    visualTransformation = PasswordVisualTransformation(),
                )
                Row {
                    TextButton(onClick = { keyPicker.launch(arrayOf("*/*")) }) {
                        Text("Import key file")
                    }
                    if (keyfilePath.isNotEmpty()) {
                        Text("Key: ${File(keyfilePath).name}", Modifier.padding(16.dp))
                    }
                }
                keyImportError?.let {
                    Text(it, color = MaterialTheme.colorScheme.error)
                }
                Row {
                    FilterChip(
                        selected = mode == "global",
                        onClick = { mode = "global" },
                        label = { Text("global") },
                    )
                    Spacer(Modifier.width(8.dp))
                    FilterChip(
                        selected = mode == "pac",
                        onClick = { mode = "pac" },
                        label = { Text("pac") },
                    )
                }
                if (mode == "pac") {
                    OutlinedTextField(pac, { pac = it }, label = { Text("PAC path or https URL") })
                }
            }
        },
        confirmButton = {
            TextButton(
                onClick = {
                    onSave(
                        initial.copy(
                            name = name,
                            addr = addr,
                            user = user,
                            password = password,
                            keyfilePath = keyfilePath,
                            mode = mode,
                            pac = pac,
                        ),
                    )
                },
            ) {
                Text("Save")
            }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}
