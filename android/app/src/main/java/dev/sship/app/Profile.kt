package dev.sship.app

import org.json.JSONArray
import org.json.JSONObject
import java.util.UUID

data class Profile(
    val id: String = UUID.randomUUID().toString(),
    val name: String,
    val addr: String,          // host:port of the SSH server
    val user: String,
    val password: String = "",
    val keyfilePath: String = "", // app-private copy of an imported key
    val hostKeyPin: String = "", // SHA256 fingerprint captured on first connect
    val generation: Long = 0,    // store mutation revision; not user-editable
    val mode: String = "global", // global | pac
    val pac: String = "",         // local path or https URL
    val port: Int = 56788,
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("id", id); put("name", name); put("addr", addr); put("user", user)
        put("password", password); put("keyfile", keyfilePath)
        put("hostKeyPin", hostKeyPin)
        put("generation", generation)
        put("mode", mode); put("pac", pac); put("port", port)
    }

    companion object {
        fun fromJson(o: JSONObject) = Profile(
            id = o.getString("id"), name = o.getString("name"),
            addr = o.getString("addr"), user = o.getString("user"),
            password = o.optString("password", ""),
            keyfilePath = o.optString("keyfile", ""),
            hostKeyPin = o.optString("hostKeyPin", ""),
            generation = o.optLong("generation", 0),
            mode = o.optString("mode", "global"),
            pac = o.optString("pac", ""),
            port = o.optInt("port", 56788),
        )
    }
}

fun List<Profile>.toJsonArray(): JSONArray = JSONArray().also { a -> forEach { a.put(it.toJson()) } }
