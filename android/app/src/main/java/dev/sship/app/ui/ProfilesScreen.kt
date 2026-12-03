package dev.sship.app.ui

import android.content.Context
import android.content.ContextWrapper
import android.net.Uri
import androidx.activity.ComponentActivity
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
import androidx.compose.foundation.text.KeyboardOptions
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
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.Switch
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.lifecycle.ViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import dev.sship.app.Profile
import dev.sship.app.ProfileField
import dev.sship.app.ProfilesStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update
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

private tailrec fun Context.findActivity(): ComponentActivity? = when (this) {
    is ComponentActivity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}

class ProfilesViewModel : ViewModel() {
    data class EditorSaveState(val saving: Boolean = false, val completed: Boolean = false)
    data class ErrorMessage(val id: Long, val text: String)

    private val _saveStates = MutableStateFlow<Map<String, EditorSaveState>>(emptyMap())
    val saveStates: StateFlow<Map<String, EditorSaveState>> = _saveStates

    private val _errorMessages = MutableStateFlow<List<ErrorMessage>>(emptyList())
    val errorMessages: StateFlow<List<ErrorMessage>> = _errorMessages
    private var nextErrorId = 0L

    fun beginSave(editorId: String): Boolean {
        val state = _saveStates.value[editorId]
        if (state?.saving == true || state?.completed == true) return false
        _saveStates.update { it + (editorId to EditorSaveState(saving = true)) }
        return true
    }

    fun completeSave(editorId: String, result: Result<Unit>) {
        _saveStates.update { states ->
            if (result.isSuccess) {
                states + (editorId to EditorSaveState(completed = true))
            } else {
                states - editorId
            }
        }
        result.exceptionOrNull()?.let { reportError(it, "Could not save profile") }
    }

    fun acknowledgeSave(editorId: String) {
        _saveStates.update { it - editorId }
    }

    fun reportError(error: Throwable, fallback: String) {
        val message = ErrorMessage(++nextErrorId, error.message ?: fallback)
        _errorMessages.update { it + message }
    }

    fun errorShown(id: Long) {
        _errorMessages.update { messages -> messages.filterNot { it.id == id } }
    }
}

@Composable
fun ProfilesScreen() {
    val context = LocalContext.current
    val profilesViewModel: ProfilesViewModel = viewModel(
        viewModelStoreOwner = context.findActivity() ?: error("ProfilesScreen requires an activity"),
    )
    val profiles by ProfilesStore.profiles.collectAsStateWithLifecycle()
    val currentId by ProfilesStore.currentId.collectAsStateWithLifecycle()
    val saveStates by profilesViewModel.saveStates.collectAsStateWithLifecycle()
    val errorMessages by profilesViewModel.errorMessages.collectAsStateWithLifecycle()
    val snackbarHostState = remember { SnackbarHostState() }
    val editorState = rememberSaveable(saver = EditorIntentStateSaver) {
        mutableStateOf<EditorIntent?>(null)
    }
    var editing by editorState
    var deletingIds by remember { mutableStateOf(setOf<String>()) }

    val nextError = errorMessages.firstOrNull()
    LaunchedEffect(nextError?.id) {
        if (nextError != null) {
            // Keep the error queued until its Snackbar is dismissed. If this
            // destination is disposed, the next composition can deliver it.
            snackbarHostState.showSnackbar(nextError.text)
            profilesViewModel.errorShown(nextError.id)
        }
    }

    fun showStorageError(error: Throwable, fallback: String) {
        profilesViewModel.reportError(error, fallback)
    }

    Scaffold(
        modifier = Modifier.fillMaxSize(),
        snackbarHost = { SnackbarHost(snackbarHostState) },
    ) { scaffoldPadding ->
        Column(Modifier.fillMaxSize().padding(scaffoldPadding).padding(16.dp)) {
            LazyColumn(Modifier.weight(1f)) {
                items(profiles, key = { it.id }) { profile ->
                    ListItem(
                        headlineContent = { Text(profile.displayName) },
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
        val saveState = saveStates[intent.id]
        val saving = saveState?.saving == true
        val saveCompleted = saveState?.completed == true
        LaunchedEffect(intent.id, saveCompleted) {
            if (saveCompleted) {
                // Completion lives in the activity ViewModel, so a recreated
                // composition closes the restored editor instead of resaving it.
                editing = null
                profilesViewModel.acknowledgeSave(intent.id)
            }
        }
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
            saving = saving || saveCompleted,
            onDismiss = {
                if (!saving && !saveCompleted) {
                    editing = null
                }
            },
            onSave = { updated, clearHostKeyPin, markImportsCommitted ->
                if (!profilesViewModel.beginSave(intent.id)) return@ProfileEditor
                val onComplete: (Result<Unit>) -> Unit = { result ->
                    profilesViewModel.completeSave(intent.id, result)
                    if (result.isSuccess) markImportsCommitted()
                }
                if (intent.isNew) {
                    ProfilesStore.add(context, updated, onComplete)
                } else {
                    ProfilesStore.update(context, updated, clearHostKeyPin, onComplete)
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
    onDismiss: () -> Unit,
    onSave: (Profile, Boolean, () -> Unit) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var name by rememberSaveable(initial.id) { mutableStateOf(initial.name) }
    var addr by rememberSaveable(initial.id) { mutableStateOf(initial.addr) }
    var user by rememberSaveable(initial.id) { mutableStateOf(initial.user) }
    var password by rememberSaveable(initial.id) { mutableStateOf(initial.password) }
    var keyfilePath by rememberSaveable(initial.id) { mutableStateOf(initial.keyfilePath) }
    var hostKeyPinCleared by rememberSaveable(initial.id) { mutableStateOf(false) }
    // Recompose from the latest store value so a background first-connect pin
    // is preserved by unrelated edits. Only the explicit clear action wins.
    val hostKeyPin = if (hostKeyPinCleared) "" else initial.hostKeyPin
    var mode by rememberSaveable(initial.id) { mutableStateOf(initial.mode) }
    var pac by rememberSaveable(initial.id) { mutableStateOf(initial.pac) }
    var stack by rememberSaveable(initial.id) { mutableStateOf(initial.stack) }
    var installServer by rememberSaveable(initial.id) { mutableStateOf(initial.installServer) }
    var excludedApps by rememberSaveable(initial.id) {
        mutableStateOf(initial.excludedApps.joinToString(","))
    }
    var showAppPicker by remember { mutableStateOf(false) }
    var port by rememberSaveable(initial.id) { mutableStateOf(initial.port.toString()) }
    val parsedPort = port.toIntOrNull()
    val portValid = parsedPort != null && parsedPort in 1..65535
    val editorProfile = initial.copy(
        name = name,
        addr = addr,
        user = user,
        password = password,
        keyfilePath = keyfilePath,
        hostKeyPin = hostKeyPin,
        mode = mode,
        pac = pac,
        stack = stack,
        installServer = installServer,
        excludedApps = if (excludedApps.isBlank()) emptyList()
        else excludedApps.split(','),
        // An invalid port has its own field error below. Retaining the initial
        // numeric value here lets the shared contract validate all other fields.
        port = parsedPort ?: initial.port,
    )
    val validationErrors = editorProfile.validationErrors()
    val addrError = validationErrors.firstOrNull { it.field == ProfileField.ADDRESS }
    val userError = validationErrors.firstOrNull { it.field == ProfileField.USER }
    var importedKeyPaths by rememberSaveable(initial.id, saver = ImportedKeyPathsStateSaver) {
        mutableStateOf(emptySet())
    }
    var importedPacPaths by rememberSaveable(initial.id, saver = ImportedKeyPathsStateSaver) {
        mutableStateOf(emptySet())
    }
    var keyImportError by rememberSaveable(initial.id) { mutableStateOf<String?>(null) }
    var pacImportError by rememberSaveable(initial.id) { mutableStateOf<String?>(null) }
    var importingKey by remember(initial.id) { mutableStateOf(false) }
    var importingPac by remember(initial.id) { mutableStateOf(false) }
    val importing = importingKey || importingPac

    fun discardSessionImport(path: String, isPac: Boolean) {
        ProfilesStore.discardImportedFile(context, path)
        if (isPac) {
            importedPacPaths = importedPacPaths - path
        } else {
            importedKeyPaths = importedKeyPaths - path
        }
    }

    fun updatePac(value: String) {
        val replaced = pac
        pac = value
        if (replaced != value && replaced in importedPacPaths) {
            discardSessionImport(replaced, isPac = true)
        }
    }

    fun dismissEditor() {
        // Existing profile files are not in these session sets. The store also
        // refuses any path still referenced by a committed profile.
        importedKeyPaths.forEach { ProfilesStore.discardImportedFile(context, it) }
        importedPacPaths.forEach { ProfilesStore.discardImportedFile(context, it) }
        onDismiss()
    }

    val keyPicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        scope.launch {
            importingKey = true
            keyImportError = null
            try {
                val imported = importKeyFile(context, uri)
                val replacedKeyPath = keyfilePath
                importedKeyPaths = importedKeyPaths + imported.absolutePath
                keyfilePath = imported.absolutePath
                if (replacedKeyPath in importedKeyPaths && replacedKeyPath != imported.absolutePath) {
                    discardSessionImport(replacedKeyPath, isPac = false)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Exception) {
                keyImportError = e.message ?: "Could not import key file"
            } finally {
                importingKey = false
            }
        }
    }

    val pacPicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        scope.launch {
            importingPac = true
            pacImportError = null
            try {
                val imported = importPacFile(context, uri)
                val replacedPacPath = pac
                importedPacPaths = importedPacPaths + imported.absolutePath
                pac = imported.absolutePath
                if (replacedPacPath in importedPacPaths && replacedPacPath != imported.absolutePath) {
                    discardSessionImport(replacedPacPath, isPac = true)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Exception) {
                pacImportError = e.message ?: "Could not import PAC file"
            } finally {
                importingPac = false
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
                OutlinedTextField(
                    value = name,
                    onValueChange = { name = it },
                    label = { Text("Name (optional)") },
                    supportingText = { Text("Defaults to the SSH address") },
                )
                OutlinedTextField(
                    value = addr,
                    onValueChange = { addr = it },
                    label = { Text("SSH address (host:22)") },
                    isError = addrError != null,
                    supportingText = { addrError?.let { Text(it.message) } },
                )
                OutlinedTextField(
                    value = port,
                    onValueChange = { port = it.filter(Char::isDigit) },
                    label = { Text("sship server port") },
                    isError = !portValid,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    supportingText = { if (!portValid) Text("Port must be between 1 and 65535") },
                )
                OutlinedTextField(
                    value = user,
                    onValueChange = { user = it },
                    label = { Text("User") },
                    isError = userError != null,
                    supportingText = { userError?.let { Text(it.message) } },
                )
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
                        Text(if (importingKey) "Importing…" else "Import key file")
                    }
                    if (keyfilePath.isNotEmpty()) {
                        Text("Key: ${File(keyfilePath).name}", Modifier.padding(16.dp))
                    }
                }
                keyImportError?.let {
                    Text(it, color = MaterialTheme.colorScheme.error)
                }
                if (hostKeyPin.isNotEmpty()) {
                    Text("Pinned SSH host key: $hostKeyPin", style = MaterialTheme.typography.bodySmall)
                    TextButton(enabled = !saving, onClick = { hostKeyPinCleared = true }) {
                        Text("Clear host key pin")
                    }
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
                // IP-version selection: dual (default) / ipv4 / ipv6. Use
                // ipv4 to work around a broken IPv6 path on some networks.
                Row {
                    FilterChip(selected = stack == "dual", onClick = { stack = "dual" }, label = { Text("dual") })
                    Spacer(Modifier.width(8.dp))
                    FilterChip(selected = stack == "ipv4", onClick = { stack = "ipv4" }, label = { Text("ipv4 only") })
                    Spacer(Modifier.width(8.dp))
                    FilterChip(selected = stack == "ipv6", onClick = { stack = "ipv6" }, label = { Text("ipv6 only") })
                }
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text("Auto-install server if absent", modifier = Modifier.weight(1f))
                    Switch(checked = installServer, onCheckedChange = { installServer = it })
                }
                TextButton(onClick = { showAppPicker = !showAppPicker }) {
                    val n = if (excludedApps.isBlank()) 0 else excludedApps.split(',').size
                    Text("Excluded apps ($n)")
                }
                if (showAppPicker) {
                    AppPicker(
                        initiallySelected = if (excludedApps.isBlank()) emptySet()
                        else excludedApps.split(',').toSet(),
                        onChange = { selected -> excludedApps = selected.joinToString(",") },
                    )
                }
                if (mode == "pac") {
                    OutlinedTextField(
                        value = pac,
                        onValueChange = ::updatePac,
                        label = { Text("PAC https URL or imported file path") },
                    )
                    TextButton(
                        enabled = !saving && !importing,
                        onClick = { pacPicker.launch(arrayOf("application/javascript", "text/plain", "*/*")) },
                    ) {
                        Text(if (importingPac) "Importing…" else "Import PAC file")
                    }
                    pacImportError?.let {
                        Text(it, color = MaterialTheme.colorScheme.error)
                    }
                }
            }
        },
        confirmButton = {
            TextButton(
                enabled = !saving && !importing && portValid && validationErrors.isEmpty(),
                onClick = {
                    onSave(editorProfile, hostKeyPinCleared) {
                        // Store update commits the profile, performs best-effort
                        // old-file cleanup, then invokes this ownership transfer.
                        importedKeyPaths = importedKeyPaths - editorProfile.keyfilePath
                        importedPacPaths = importedPacPaths - editorProfile.pac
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

private suspend fun importKeyFile(context: Context, uri: Uri): File =
    importDocument(context, uri, "keys", "key")

private suspend fun importPacFile(context: Context, uri: Uri): File =
    importDocument(context, uri, "pac", "profile")

private suspend fun importDocument(
    context: Context,
    uri: Uri,
    directory: String,
    prefix: String,
): File = withContext(Dispatchers.IO) {
    // The Go engine reads plain paths, so copy the SAF document into
    // app-private storage instead of retaining the content URI.
    val dest = File(context.filesDir, "$directory/${UUID.randomUUID()}_$prefix")
    var complete = false
    try {
        val parent = dest.parentFile ?: throw IOException("Cannot create private file storage")
        if (!parent.exists() && !parent.mkdirs()) throw IOException("Cannot create private file storage")
        val input = context.contentResolver.openInputStream(uri)
            ?: throw IOException("Cannot open selected document")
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
