package dev.sship.app.ui

import android.content.Context
import android.net.Uri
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
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.sship.app.Profile
import dev.sship.app.ProfilesStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException
import java.util.UUID

private data class EditorIntent(val id: String, val isNew: Boolean)

// Save the explicit New/Edit intent, including the generated id for a new
// profile. The editor never infers intent from mutable list membership.
private val EditorIntentStateSaver = Saver<MutableState<EditorIntent?>, String>(
    save = { state -> state.value?.let { "${it.isNew}:${it.id}" } ?: "" },
    restore = { saved ->
        mutableStateOf(
            if (saved.isEmpty()) {
                null
            } else {
                EditorIntent(id = saved.substringAfter(':'), isNew = saved.substringBefore(':').toBoolean())
            },
        )
    },
)

// Only files imported by this editor session are disposable on Cancel. A set
// survives recreation so restored committed key paths never become disposable
// merely because they appear in the profile's keyfile field.
private val ImportedKeyPathsStateSaver = Saver<MutableState<Set<String>>, ArrayList<String>>(
    save = { state -> ArrayList(state.value) },
    restore = { saved -> mutableStateOf(saved.toSet()) },
)

@Composable
fun ProfilesScreen() {
    val context = LocalContext.current
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    val scope = rememberCoroutineScope()
    val snackbarHostState = remember { SnackbarHostState() }
    val editorState = rememberSaveable(saver = EditorIntentStateSaver) {
        mutableStateOf<EditorIntent?>(null)
    }
    var editing by editorState
    var saving by remember(editing?.id) { mutableStateOf(false) }
    var saveError by remember(editing?.id) { mutableStateOf<String?>(null) }
    var deletingIds by remember { mutableStateOf(setOf<String>()) }

    fun showStorageError(error: Throwable, fallback: String) {
        scope.launch { snackbarHostState.showSnackbar(error.message ?: fallback) }
    }

    Scaffold(
        modifier = Modifier.fillMaxSize(),
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { scaffoldPadding ->
        Column(Modifier.fillMaxSize().padding(scaffoldPadding).padding(16.dp)) {
            LazyColumn(Modifier.weight(1f)) {
                items(profiles, key = { it.id }) { profile ->
                    ListItem(
                        headlineContent = { Text(profile.name) },
                        supportingContent = { Text("${profile.user}@${profile.addr}") },
                        leadingContent = {
                            RadioButton(
                                selected = profile.id == currentId,
                                onClick = {
                                    ProfilesStore.setCurrent(context, profile.id) { result ->
                                        result.exceptionOrNull()?.let {
                                            showStorageError(it, "Could not select profile")
                                        }
                                    }
                                },
                            )
                        },
                        trailingContent = {
                            Row {
                                TextButton(onClick = { editing = EditorIntent(profile.id, isNew = false) }) {
                                    Text("Edit")
                                }
                                TextButton(
                                    enabled = profile.id !in deletingIds,
                                    onClick = {
                                        deletingIds = deletingIds + profile.id
                                        ProfilesStore.delete(context, profile.id) { result ->
                                            deletingIds = deletingIds - profile.id
                                            result.exceptionOrNull()?.let {
                                                showStorageError(it, "Could not delete profile")
                                            }
                                        }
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
                onClick = {
                    val newProfile = Profile(name = "", addr = "", user = "")
                    editing = EditorIntent(newProfile.id, isNew = true)
                },
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text("Add profile")
            }
        }
    }

    editing?.let { intent ->
        // If another accepted mutation deleted an edited record, retain the
        // dialog so Save returns a structured not-found error instead of
        // silently recreating that record.
        val initial = if (intent.isNew) {
            Profile(id = intent.id, name = "", addr = "", user = "")
        } else {
            profiles.firstOrNull { it.id == intent.id }
                ?: Profile(id = intent.id, name = "", addr = "", user = "")
        }
        ProfileEditor(
            initial = initial,
            isNew = intent.isNew,
            saving = saving,
            saveError = saveError,
            onDismiss = {
                if (!saving) {
                    editing = null
                    saveError = null
                }
            },
            onSave = { updated, markKeyCommitted ->
                if (saving) return@ProfileEditor
                saving = true
                saveError = null
                val onComplete: (Result<Unit>) -> Unit = { result ->
                    saving = false
                    result.fold(
                        onSuccess = {
                            markKeyCommitted()
                            editing = null
                        },
                        onFailure = { saveError = it.message ?: "Could not save profile" },
                    )
                }
                if (intent.isNew) {
                    ProfilesStore.add(context, updated, onComplete)
                } else {
                    ProfilesStore.update(context, updated, onComplete)
                }
            },
        )
    }
}

@Composable
fun ProfileEditor(
    initial: Profile,
    isNew: Boolean,
    saving: Boolean,
    saveError: String?,
    onDismiss: () -> Unit,
    onSave: (Profile, () -> Unit) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var name by rememberSaveable(initial.id) { mutableStateOf(initial.name) }
    var addr by rememberSaveable(initial.id) { mutableStateOf(initial.addr) }
    var user by rememberSaveable(initial.id) { mutableStateOf(initial.user) }
    var password by rememberSaveable(initial.id) { mutableStateOf(initial.password) }
    var keyfilePath by rememberSaveable(initial.id) { mutableStateOf(initial.keyfilePath) }
    var mode by rememberSaveable(initial.id) { mutableStateOf(initial.mode) }
    var pac by rememberSaveable(initial.id) { mutableStateOf(initial.pac) }
    var importedKeyPaths by rememberSaveable(initial.id, saver = ImportedKeyPathsStateSaver) {
        mutableStateOf(emptySet())
    }
    var keyImportError by rememberSaveable(initial.id) { mutableStateOf<String?>(null) }
    var importing by remember(initial.id) { mutableStateOf(false) }

    fun dismissEditor() {
        // Existing profile keys are not in this session set. The store also
        // refuses any path still referenced by a committed profile.
        importedKeyPaths.forEach { ProfilesStore.discardImportedKey(context, it) }
        onDismiss()
    }

    val keyPicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        scope.launch {
            importing = true
            keyImportError = null
            try {
                val imported = importKeyFile(context, uri)
                val replacedKeyPath = keyfilePath
                val replacedSessionImport = replacedKeyPath in importedKeyPaths
                importedKeyPaths = importedKeyPaths + imported.absolutePath
                keyfilePath = imported.absolutePath
                if (replacedSessionImport && replacedKeyPath != imported.absolutePath) {
                    importedKeyPaths = importedKeyPaths - replacedKeyPath
                    ProfilesStore.discardImportedKey(context, replacedKeyPath)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Exception) {
                keyImportError = e.message ?: "Could not import key file"
            } finally {
                importing = false
            }
        }
    }

    AlertDialog(
        onDismissRequest = { if (!saving) dismissEditor() },
        title = { Text(if (isNew) "New profile" else "Edit profile") },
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
                    TextButton(
                        enabled = !saving && !importing,
                        onClick = { keyPicker.launch(arrayOf("*/*")) },
                    ) {
                        Text(if (importing) "Importing…" else "Import key file")
                    }
                    if (keyfilePath.isNotEmpty()) {
                        Text("Key: ${File(keyfilePath).name}", Modifier.padding(16.dp))
                    }
                }
                keyImportError?.let {
                    Text(it, color = MaterialTheme.colorScheme.error)
                }
                saveError?.let {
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
                enabled = !saving && !importing,
                onClick = {
                    val updated = initial.copy(
                        name = name,
                        addr = addr,
                        user = user,
                        password = password,
                        keyfilePath = keyfilePath,
                        mode = mode,
                        pac = pac,
                    )
                    onSave(updated) {
                        // Store update commits the profile, performs best-effort
                        // old-key cleanup, then invokes this ownership transfer.
                        importedKeyPaths = importedKeyPaths - updated.keyfilePath
                    }
                },
            ) {
                Text(if (saving) "Saving…" else "Save")
            }
        },
        dismissButton = {
            TextButton(enabled = !saving, onClick = { dismissEditor() }) { Text("Cancel") }
        },
    )
}

private suspend fun importKeyFile(context: Context, uri: Uri): File = withContext(Dispatchers.IO) {
    // The Go engine reads plain paths, so copy the SAF document into
    // app-private storage instead of retaining the content URI.
    val dest = File(context.filesDir, "keys/${UUID.randomUUID()}_key")
    var complete = false
    try {
        val parent = dest.parentFile ?: throw IOException("Cannot create key storage")
        if (!parent.exists() && !parent.mkdirs()) throw IOException("Cannot create key storage")
        val input = context.contentResolver.openInputStream(uri)
            ?: throw IOException("Cannot open selected key file")
        input.use { source ->
            dest.outputStream().use { output -> source.copyTo(output) }
        }
        complete = true
        dest
    } finally {
        // Covers failed copies and cancellation while a provider is copying.
        if (!complete) dest.delete()
    }
}
