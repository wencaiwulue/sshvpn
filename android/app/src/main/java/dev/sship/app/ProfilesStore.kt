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

    suspend fun load(ctx: Context) = mutex.withLock {
        withContext(Dispatchers.IO) {
            val f = file(ctx)
            val list = if (f.exists()) {
                val arr = JSONArray(f.readText())
                (0 until arr.length()).map { Profile.fromJson(arr.getJSONObject(it)) }
            } else emptyList()
            _profiles.value = list
            _currentId.value = list.firstOrNull()?.id
        }
    }

    suspend fun save(ctx: Context, list: List<Profile>) = mutex.withLock {
        withContext(Dispatchers.IO) {
            file(ctx).writeText(list.toJsonArray().toString())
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
            java.io.File(ctx.filesDir, "current_profile").writeText(id ?: "")
        }
    }

    fun current(): Profile? = _profiles.value.firstOrNull { it.id == _currentId.value }
}
