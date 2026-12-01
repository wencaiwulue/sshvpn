package dev.sship.app

import android.content.Context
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
                    (0 until arr.length()).map { Profile.fromJson(arr.getJSONObject(it)) }
                } catch (e: org.json.JSONException) {
                    emptyList()
                } catch (e: IOException) {
                    // Unreadable storage follows the same safe fallback as
                    // malformed JSON rather than crashing startup.
                    emptyList()
                }
            } else emptyList()
            // Restore the persisted selection; an empty or stale id falls
            // back to the first profile. This is the sole fallback policy.
            val saved = runCatching { currentFile(ctx).readText().trim() }.getOrNull()
            _profiles.value = list
            _currentId.value = list.firstOrNull { it.id == saved }?.id ?: list.firstOrNull()?.id
        }
    }

    fun add(ctx: Context, p: Profile, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> addTransaction(appCtx, p) }
    }

    fun update(ctx: Context, p: Profile, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> updateTransaction(appCtx, p) }
    }

    fun delete(ctx: Context, id: String, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> deleteTransaction(appCtx, id) }
    }

    fun setCurrent(ctx: Context, id: String?, onComplete: (Result<Unit>) -> Unit) {
        submit(ctx, onComplete) { appCtx -> setCurrentTransaction(appCtx, id) }
    }

    /** Delete a newly imported key that was never committed to a profile. */
    fun discardImportedKey(ctx: Context, path: String) {
        if (path.isEmpty()) return
        val appCtx = ctx.applicationContext
        mutationScope.launch {
            // Dismissal has no UI left on which to report cleanup failures;
            // committed profile cleanup remains a structured operation error.
            runCatching { deleteManagedKeyFile(appCtx, path) }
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
        if (_profiles.value.any { it.id == p.id }) {
            return@withLock Result.failure(ProfileAlreadyExistsException(p.id))
        }
        val updated = _profiles.value + p
        withContext(Dispatchers.IO) {
            writeProfiles(ctx, updated)
            writeCurrent(ctx, p.id)
        }
        _profiles.value = updated
        _currentId.value = p.id
        Result.success(Unit)
    }

    private suspend fun updateTransaction(ctx: Context, p: Profile): Result<Unit> = mutex.withLock {
        val previous = _profiles.value.firstOrNull { it.id == p.id }
            ?: return@withLock Result.failure(ProfileNotFoundException(p.id))
        // Compute from the latest list only after taking the transaction lock.
        val updated = _profiles.value.map { if (it.id == p.id) p else it }
        withContext(Dispatchers.IO) { writeProfiles(ctx, updated) }
        _profiles.value = updated
        if (previous.keyfilePath != p.keyfilePath) {
            try {
                deleteManagedKeyFile(ctx, previous.keyfilePath)
            } catch (e: Exception) {
                return@withLock Result.failure(
                    IOException("Profile saved, but the replaced key file could not be deleted", e),
                )
            }
        }
        Result.success(Unit)
    }

    private suspend fun deleteTransaction(ctx: Context, id: String): Result<Unit> = mutex.withLock {
        val deleted = _profiles.value.firstOrNull { it.id == id }
            ?: return@withLock Result.failure(ProfileNotFoundException(id))
        val updated = _profiles.value.filterNot { it.id == id }
        val nextCurrent = if (_currentId.value == id) updated.firstOrNull()?.id else _currentId.value
        withContext(Dispatchers.IO) {
            // Persist a still-valid next selection before removing the old
            // profile. A failed second write therefore cannot leave a
            // persisted current_profile pointing at a deleted record.
            if (nextCurrent != _currentId.value) writeCurrent(ctx, nextCurrent)
            writeProfiles(ctx, updated)
        }
        _profiles.value = updated
        _currentId.value = nextCurrent
        try {
            deleteManagedKeyFile(ctx, deleted.keyfilePath)
        } catch (e: Exception) {
            return@withLock Result.failure(
                IOException("Profile deleted, but its key file could not be deleted", e),
            )
        }
        Result.success(Unit)
    }

    private suspend fun setCurrentTransaction(ctx: Context, id: String?): Result<Unit> = mutex.withLock {
        if (id != null && _profiles.value.none { it.id == id }) {
            return@withLock Result.failure(ProfileNotFoundException(id))
        }
        withContext(Dispatchers.IO) { writeCurrent(ctx, id) }
        // Publish only after the durable write, not before it.
        _currentId.value = id
        Result.success(Unit)
    }

    private fun writeProfiles(ctx: Context, list: List<Profile>) {
        // Atomic: write a sibling temp file then rename, so a crash mid-write
        // can never truncate profiles.json.
        val payload = list.toJsonArray().toString()
        val tmp = File(ctx.filesDir, "profiles.json.tmp")
        tmp.writeText(payload)
        if (!tmp.renameTo(file(ctx))) {
            // Same directory, so rename should not fail — but do not lose the
            // save if it somehow does.
            file(ctx).writeText(payload)
            tmp.delete()
        }
    }

    private fun writeCurrent(ctx: Context, id: String?) {
        currentFile(ctx).writeText(id ?: "")
    }

    private fun managedKeyFile(ctx: Context, path: String): File? {
        if (path.isEmpty()) return null
        val keysDir = File(ctx.filesDir, "keys").canonicalFile
        val candidate = File(path).canonicalFile
        return candidate.takeIf { it.parentFile == keysDir }
    }

    private fun deleteManagedKeyFile(ctx: Context, path: String) {
        val key = managedKeyFile(ctx, path) ?: return
        if (key.exists() && !key.delete()) {
            throw IOException("Could not delete private key file ${key.name}")
        }
    }

    fun current(): Profile? = _profiles.value.firstOrNull { it.id == _currentId.value }
}
