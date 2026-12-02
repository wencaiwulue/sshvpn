package dev.sship.app

import android.content.Context
import android.util.Log
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import org.json.JSONArray
import java.io.File
import java.io.IOException

class ProfileAlreadyExistsException(id: String) :
    IllegalStateException("A profile with id $id already exists")

class ProfileNotFoundException(id: String) :
    NoSuchElementException("Profile $id no longer exists")

class ProfileGenerationMismatchException(id: String) :
    IllegalStateException("Profile $id changed while the SSH host key was being pinned")

object ProfilesStore {
    private val mutex = Mutex()

    // Accepted mutations must finish even when the Compose destination that
    // submitted them leaves composition. The process-owned store owns this
    // application-lifetime scope; callbacks return to the main dispatcher.
    private val mutationScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    private val _profiles = MutableStateFlow<List<Profile>>(emptyList())
    val profiles: StateFlow<List<Profile>> = _profiles

    private val _currentId = MutableStateFlow<String?>(null)
    val currentId: StateFlow<String?> = _currentId

    private fun file(ctx: Context) = File(ctx.filesDir, "profiles.json")
    private fun currentFile(ctx: Context) = File(ctx.filesDir, "current_profile")

    suspend fun load(ctx: Context) = mutex.withLock {
        withContext(Dispatchers.IO) {
            val f = file(ctx)
            // A truncated or otherwise corrupt profiles.json (crash mid-write,
            // full disk) must not crash the app: fall back to no profiles.
            val list = if (f.exists()) {
                try {
                    val arr = JSONArray(f.readText())
                    (0 until arr.length()).mapNotNull { index ->
                        try {
                            Profile.fromJson(arr.getJSONObject(index))
                        } catch (e: Exception) {
                            Log.w("ProfilesStore", "Dropping invalid profile at index $index", e)
                            null
                        }
                    }
                } catch (e: org.json.JSONException) {
                    emptyList()
                } catch (e: IOException) {
                    // Unreadable storage follows the same safe fallback as
                    // malformed JSON rather than crashing startup.
                    emptyList()
                }
            } else emptyList()
            // Recovery invariant: two-file commits rename profiles.json first,
            // then current_profile. A crash between those renames can leave a
            // stale selection, so an empty or absent id always falls back to
            // the first loaded profile. This is the sole fallback policy.
            val saved = runCatching { currentFile(ctx).readText().trim() }.getOrNull()
            _profiles.value = list
            _currentId.value = list.firstOrNull { it.id == saved }?.id ?: list.firstOrNull()?.id
        }
    }

    fun add(ctx: Context, p: Profile, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> addTransaction(appCtx, p) }
    }

    fun update(
        ctx: Context,
        p: Profile,
        clearHostKeyPin: Boolean = false,
        onComplete: (Result<Unit>) -> Unit,
    ) {
        submit(ctx, onComplete) { appCtx -> updateTransaction(appCtx, p, clearHostKeyPin) }
    }

    /**
     * Merge only a first-use host-key pin into the latest profile. The expected
     * generation prevents a slow SSH Prepare from writing into a profile that
     * was edited or replaced while the connection was in flight.
     */
    suspend fun mergeHostKeyPin(
        ctx: Context,
        id: String,
        expectedGeneration: Long,
        hostKeyPin: String,
    ): Result<Profile> {
        val appCtx = ctx.applicationContext
        return try {
            mergeHostKeyPinTransaction(appCtx, id, expectedGeneration, hostKeyPin)
        } catch (ce: CancellationException) {
            throw ce
        } catch (e: Exception) {
            Result.failure(e)
        }
    }

    fun delete(ctx: Context, id: String, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> deleteTransaction(appCtx, id) }
    }

    fun setCurrent(ctx: Context, id: String?, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> setCurrentTransaction(appCtx, id) }
    }

    /** Best-effort cleanup for session imports that no saved profile references. */
    fun discardImportedFile(ctx: Context, path: String) {
        if (path.isEmpty()) return
        val appCtx = ctx.applicationContext
        mutationScope.launch {
            mutex.withLock {
                // A recreated editor can still hold an import in its saved
                // session set after Save committed it. Never delete a live file.
                if (_profiles.value.any { it.keyfilePath == path || it.pac == path }) return@withLock
                bestEffortDeleteManagedFile(appCtx, path, "Could not discard imported file")
            }
        }
    }

    private fun submit(
        ctx: Context,
        onComplete: (Result<Unit>) -> Unit,
        operation: suspend (Context) -> Result<Unit>,
    ) {
        val appCtx = ctx.applicationContext
        mutationScope.launch {
            val result = try {
                operation(appCtx)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Exception) {
                Result.failure(e)
            }
            withContext(Dispatchers.Main) {
                onComplete(result)
            }
        }
    }

    private suspend fun addTransaction(ctx: Context, p: Profile): Result<Unit> = mutex.withLock {
        val validationErrors = p.validationErrors()
        if (validationErrors.isNotEmpty()) {
            return@withLock Result.failure(InvalidProfileException(validationErrors))
        }
        if (_profiles.value.any { it.id == p.id }) {
            return@withLock Result.failure(ProfileAlreadyExistsException(p.id))
        }
        commitState(ctx, _profiles.value + p, p.id)
    }

    private suspend fun updateTransaction(
        ctx: Context,
        p: Profile,
        clearHostKeyPin: Boolean,
    ): Result<Unit> = mutex.withLock {
        val validationErrors = p.validationErrors()
        if (validationErrors.isNotEmpty()) {
            return@withLock Result.failure(InvalidProfileException(validationErrors))
        }
        val previous = _profiles.value.firstOrNull { it.id == p.id }
            ?: return@withLock Result.failure(ProfileNotFoundException(p.id))
        // Compute from the latest list only after taking the transaction lock.
        // An ordinary editor save cannot erase a pin stored by a background
        // connection; only the editor's explicit clear action may do so.
        val committed = p.copy(
            hostKeyPin = if (clearHostKeyPin) "" else previous.hostKeyPin,
            generation = previous.generation + 1,
        )
        val updated = _profiles.value.map { if (it.id == p.id) committed else it }
        val result = commitState(ctx, updated, _currentId.value)
        if (result.isSuccess) {
            // The new profile (and its paths) is already committed. Cleanup is
            // best effort and must not turn that success into a UI failure.
            if (previous.keyfilePath != committed.keyfilePath) {
                bestEffortDeleteManagedFile(ctx, previous.keyfilePath, "Could not delete replaced key")
            }
            if (previous.pac != committed.pac) {
                bestEffortDeleteManagedFile(ctx, previous.pac, "Could not delete replaced PAC file")
            }
        }
        result
    }

    private suspend fun mergeHostKeyPinTransaction(
        ctx: Context,
        id: String,
        expectedGeneration: Long,
        hostKeyPin: String,
    ): Result<Profile> = mutex.withLock {
        val latest = _profiles.value.firstOrNull { it.id == id }
            ?: return@withLock Result.failure(ProfileNotFoundException(id))
        if (latest.generation != expectedGeneration) {
            return@withLock Result.failure(ProfileGenerationMismatchException(id))
        }
        val pinned = latest.copy(hostKeyPin = hostKeyPin, generation = latest.generation + 1)
        val updated = _profiles.value.map { if (it.id == id) pinned else it }
        // Paths and all other fields come from latest, so no imported key/PAC
        // file becomes replaced or eligible for cleanup during this merge.
        commitProfiles(ctx, updated).map { pinned }
    }

    private suspend fun deleteTransaction(ctx: Context, id: String): Result<Unit> = mutex.withLock {
        val deleted = _profiles.value.firstOrNull { it.id == id }
            ?: return@withLock Result.failure(ProfileNotFoundException(id))
        val updated = _profiles.value.filterNot { it.id == id }
        val nextCurrent = if (_currentId.value == id) updated.firstOrNull()?.id else _currentId.value
        val result = commitState(ctx, updated, nextCurrent)
        if (result.isSuccess) {
            bestEffortDeleteManagedFile(ctx, deleted.keyfilePath, "Could not delete profile key")
            bestEffortDeleteManagedFile(ctx, deleted.pac, "Could not delete profile PAC file")
        }
        result
    }

    private suspend fun setCurrentTransaction(ctx: Context, id: String?): Result<Unit> = mutex.withLock {
        if (id != null && _profiles.value.none { it.id == id }) {
            return@withLock Result.failure(ProfileNotFoundException(id))
        }
        val previous = _currentId.value
        try {
            withContext(Dispatchers.IO) { writeCurrent(ctx, id) }
            // Publish only after the durable write, not before it.
            _currentId.value = id
            Result.success(Unit)
        } catch (ce: CancellationException) {
            _currentId.value = previous
            throw ce
        } catch (e: Exception) {
            _currentId.value = previous
            Result.failure(e)
        }
    }

    /** Commit only profiles.json; selection and its durable file are untouched. */
    private suspend fun commitProfiles(ctx: Context, updated: List<Profile>): Result<Unit> {
        val previousProfiles = _profiles.value
        return try {
            withContext(Dispatchers.IO) { writeProfiles(ctx, updated) }
            _profiles.value = updated
            Result.success(Unit)
        } catch (ce: CancellationException) {
            _profiles.value = previousProfiles
            throw ce
        } catch (e: Exception) {
            _profiles.value = previousProfiles
            Result.failure(e)
        }
    }

    /** Commit one in-memory snapshot to both files, or leave that snapshot unchanged. */
    private suspend fun commitState(
        ctx: Context,
        updated: List<Profile>,
        nextCurrent: String?,
    ): Result<Unit> {
        val previousProfiles = _profiles.value
        val previousCurrent = _currentId.value
        return try {
            withContext(Dispatchers.IO) { writeProfilesAndCurrent(ctx, updated, nextCurrent) }
            _profiles.value = updated
            _currentId.value = nextCurrent
            Result.success(Unit)
        } catch (ce: CancellationException) {
            _profiles.value = previousProfiles
            _currentId.value = previousCurrent
            throw ce
        } catch (e: Exception) {
            _profiles.value = previousProfiles
            _currentId.value = previousCurrent
            Result.failure(e)
        }
    }

    /** Atomically replace only the profile list, rolling back a failed rename. */
    private fun writeProfiles(ctx: Context, list: List<Profile>) {
        val profilesFile = file(ctx)
        val backup = File(ctx.filesDir, "profiles.json.bak")
        val tmp = File(ctx.filesDir, "profiles.json.tmp")
        var backupPrepared = false
        var committed = false
        try {
            createBackup(profilesFile, backup)
            backupPrepared = true
            tmp.writeText(list.toJsonArray().toString())
            replaceStagedFile(tmp, profilesFile)
            committed = true
        } catch (e: Exception) {
            try {
                if (backupPrepared) restoreBackup(backup, profilesFile)
            } catch (rollbackError: Exception) {
                e.addSuppressed(rollbackError)
            }
            throw e
        } finally {
            tmp.delete()
            if (committed) backup.delete()
        }
    }

    /**
     * Durability invariant: either the whole operation is durable, or neither
     * file changes. Backups let a failed second rename roll the first one back.
     */
    private fun writeProfilesAndCurrent(ctx: Context, list: List<Profile>, id: String?) {
        val profilesFile = file(ctx)
        val currentFile = currentFile(ctx)
        val profilesBackup = File(ctx.filesDir, "profiles.json.bak")
        val currentBackup = File(ctx.filesDir, "current_profile.bak")
        val profilesTmp = File(ctx.filesDir, "profiles.json.tmp")
        val currentTmp = File(ctx.filesDir, "current_profile.tmp")
        var profilesBackupPrepared = false
        var currentBackupPrepared = false
        var committed = false
        try {
            createBackup(profilesFile, profilesBackup)
            profilesBackupPrepared = true
            createBackup(currentFile, currentBackup)
            currentBackupPrepared = true
            // Stage both payloads before replacing either durable file.
            profilesTmp.writeText(list.toJsonArray().toString())
            currentTmp.writeText(id ?: "")
            replaceStagedFile(profilesTmp, profilesFile)
            replaceStagedFile(currentTmp, currentFile)
            committed = true
        } catch (e: Exception) {
            try {
                if (profilesBackupPrepared) restoreBackup(profilesBackup, profilesFile)
                if (currentBackupPrepared) restoreBackup(currentBackup, currentFile)
            } catch (rollbackError: Exception) {
                e.addSuppressed(rollbackError)
            }
            throw e
        } finally {
            profilesTmp.delete()
            currentTmp.delete()
            if (committed) {
                profilesBackup.delete()
                currentBackup.delete()
            }
        }
    }

    private fun createBackup(target: File, backup: File) {
        if (target.exists()) {
            target.copyTo(backup, overwrite = true)
        } else if (backup.exists() && !backup.delete()) {
            // An absent backup records that the target did not exist; never let
            // a stale backup turn rollback into a resurrection of old data.
            throw IOException("Could not clear stale backup ${backup.name}")
        }
    }

    private fun restoreBackup(backup: File, target: File) {
        if (backup.exists()) {
            // Restore by same-directory rename as well; a failed rollback must
            // not truncate the only complete copy of the previous state.
            replaceStagedFile(backup, target)
        } else if (target.exists() && !target.delete()) {
            throw IOException("Could not remove new file ${target.name} during rollback")
        }
    }

    private fun writeCurrent(ctx: Context, id: String?) {
        val tmp = File(ctx.filesDir, "current_profile.tmp")
        try {
            tmp.writeText(id ?: "")
            replaceStagedFile(tmp, currentFile(ctx))
        } finally {
            tmp.delete()
        }
    }

    private fun replaceStagedFile(tmp: File, target: File) {
        // Same-directory rename prevents a crash mid-write from truncating the
        // target. Do not fall back to a non-atomic direct write.
        if (!tmp.renameTo(target)) {
            throw IOException("Could not atomically replace ${target.name}")
        }
    }

    private fun managedPrivateFile(ctx: Context, path: String, directory: String): File? {
        if (path.isEmpty()) return null
        val parent = File(ctx.filesDir, directory).canonicalFile
        val candidate = File(path).canonicalFile
        return candidate.takeIf { it.parentFile == parent }
    }

    private fun bestEffortDeleteManagedFile(ctx: Context, path: String, message: String) {
        // Callers hold the transaction mutex after publishing the updated list.
        // Multiple profiles may intentionally share one imported key/PAC file.
        if (_profiles.value.any { it.keyfilePath == path || it.pac == path }) return
        try {
            deleteManagedFile(ctx, path, "keys")
            deleteManagedFile(ctx, path, "pac")
        } catch (e: Exception) {
            Log.w("ProfilesStore", message, e)
        }
    }

    private fun deleteManagedFile(ctx: Context, path: String, directory: String) {
        val file = managedPrivateFile(ctx, path, directory) ?: return
        if (file.exists() && !file.delete()) {
            throw IOException("Could not delete managed private file ${file.name}")
        }
    }

    fun current(): Profile? = _profiles.value.firstOrNull { it.id == _currentId.value }
}
