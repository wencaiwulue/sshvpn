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
        fun fromJson(o: JSONObject): Profile {
            // Schema contract: required fields must be non-empty strings. Missing,
            // wrongly typed, or empty required fields throw so the store drops
            // only this entry with Log.w. A present port must be an Int in range;
            // numeric strings are deliberately rejected instead of coerced.
            fun requiredString(key: String): String {
                val value = o.get(key)
                require(value is String) { "field $key must be a string" }
                require(value.isNotEmpty()) { "field $key must not be empty" }
                return value
            }

            val mode = o.optString("mode", "global")
            require(mode == "global" || mode == "pac") { "field mode must be global or pac" }
            val port = if (o.has("port")) {
                val value = o.get("port")
                require(value is Int) { "field port must be an integer" }
                require(value in 1..65535) { "field port must be in 1..65535" }
                value
            } else 56788

            return Profile(
                id = requiredString("id"), name = requiredString("name"),
                addr = requiredString("addr"), user = requiredString("user"),
                password = o.optString("password", ""),
                keyfilePath = o.optString("keyfile", ""),
                hostKeyPin = o.optString("hostKeyPin", ""),
                generation = o.optLong("generation", 0),
                mode = mode,
                pac = o.optString("pac", ""),
                port = port,
            )
        }
    }
}

fun List<Profile>.toJsonArray(): JSONArray = JSONArray().also { a -> forEach { a.put(it.toJson()) } }
