package dev.sship.app

import android.content.Context
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import org.json.JSONArray

object ProfilesStore {
    private val mutex = Mutex()
    private val _profiles = MutableStateFlow<List<Profile>>(emptyList())
    val profiles: StateFlow<List<Profile>> = _profiles

    private val _currentId = MutableStateFlow<String?>(null)
    val currentId: StateFlow<String?> = _currentId

    private fun file(ctx: Context) = java.io.File(ctx.filesDir, "profiles.json")
    private fun currentFile(ctx: Context) = java.io.File(ctx.filesDir, "current_profile")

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
                } catch (e: java.io.IOException) {
                    // Unreadable storage follows the same safe fallback as
                    // malformed JSON rather than crashing startup.
                    emptyList()
                }
            } else emptyList()
            // Restore the persisted selection; an empty or stale id falls
            // back to the first profile.
            val saved = runCatching { currentFile(ctx).readText().trim() }.getOrNull()
            _profiles.value = list
            _currentId.value = list.firstOrNull { it.id == saved }?.id ?: list.firstOrNull()?.id
        }
    }

    suspend fun save(ctx: Context, list: List<Profile>) = mutex.withLock {
        withContext(Dispatchers.IO) {
            // Atomic: write a sibling temp file then rename, so a crash
            // mid-write can never truncate profiles.json.
            val payload = list.toJsonArray().toString()
            val tmp = java.io.File(ctx.filesDir, "profiles.json.tmp")
            tmp.writeText(payload)
            if (!tmp.renameTo(file(ctx))) {
                // Same directory, so rename should not fail — but do not
                // lose the save if it somehow does.
                file(ctx).writeText(payload)
                tmp.delete()
            }
            _profiles.value = list
        }
    }

    suspend fun add(ctx: Context, p: Profile) { save(ctx, _profiles.value + p); setCurrent(ctx, p.id) }
    suspend fun update(ctx: Context, p: Profile) { save(ctx, _profiles.value.map { if (it.id == p.id) p else it }) }
    suspend fun delete(ctx: Context, id: String) {
        save(ctx, _profiles.value.filterNot { it.id == id })
        if (_currentId.value == id) setCurrent(ctx, _profiles.value.firstOrNull()?.id)
    }

    suspend fun setCurrent(ctx: Context, id: String?) = mutex.withLock {
        _currentId.value = id
        withContext(Dispatchers.IO) {
            currentFile(ctx).writeText(id ?: "")
        }
    }

    fun current(): Profile? = _profiles.value.firstOrNull { it.id == _currentId.value }
}
