package dev.sship.app

import org.json.JSONArray
import org.json.JSONObject
import java.util.UUID

enum class ProfileField { ID, ADDRESS, USER, PORT, MODE }

data class ProfileFieldError(val field: ProfileField, val message: String)

class InvalidProfileException(val errors: List<ProfileFieldError>) :
    IllegalArgumentException(errors.joinToString("; ") { "${it.field}: ${it.message}" })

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
    val stack: String = "dual", // dual | ipv4 | ipv6 — IP version on the VPN interface
    val installServer: Boolean = false, // auto-install the server on the remote host when absent
    // Package names of apps whose traffic bypasses the VPN entirely (banking
    // apps and others that refuse to work behind a VPN interface).
    val excludedApps: List<String> = emptyList(),
) {
    // Display name is deliberately optional. Older editors could save it empty,
    // so every display surface falls back to the stable, useful SSH address.
    val displayName: String
        get() = name.ifEmpty { addr }

    // Shared mutation contract used by both the editor and ProfilesStore:
    // id/addr/user are required non-empty; display name may be empty; port and
    // mode use the same constraints as JSON deserialization.
    fun validationErrors(): List<ProfileFieldError> = buildList {
        if (id.isEmpty()) add(ProfileFieldError(ProfileField.ID, "Profile id is required"))
        if (addr.isEmpty()) add(ProfileFieldError(ProfileField.ADDRESS, "SSH address is required"))
        if (user.isEmpty()) add(ProfileFieldError(ProfileField.USER, "User is required"))
        if (port !in 1..65535) add(ProfileFieldError(ProfileField.PORT, "Port must be between 1 and 65535"))
        if (mode != "global" && mode != "pac") {
            add(ProfileFieldError(ProfileField.MODE, "Mode must be global or pac"))
        }
    }

    fun toJson(): JSONObject = JSONObject().apply {
        put("id", id); put("name", name); put("addr", addr); put("user", user)
        put("password", password); put("keyfile", keyfilePath)
        put("hostKeyPin", hostKeyPin)
        put("generation", generation)
        put("mode", mode); put("pac", pac); put("port", port); put("stack", stack); put("installServer", installServer); put("excludedApps", org.json.JSONArray(excludedApps))
    }

    companion object {
        fun fromJson(o: JSONObject): Profile {
            // Load schema: required keys must be strings with the correct types.
            // id/addr/user must also be non-empty. name remains presence/type
            // checked but may be empty so records saved by older editors survive.
            fun requiredString(key: String, nonEmpty: Boolean = true): String {
                val value = o.get(key)
                require(value is String) { "field $key must be a string" }
                require(!nonEmpty || value.isNotEmpty()) { "field $key must not be empty" }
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
                id = requiredString("id"), name = requiredString("name", nonEmpty = false),
                addr = requiredString("addr"), user = requiredString("user"),
                password = o.optString("password", ""),
                keyfilePath = o.optString("keyfile", ""),
                hostKeyPin = o.optString("hostKeyPin", ""),
                generation = o.optLong("generation", 0),
                mode = mode,
                pac = o.optString("pac", ""),
                port = port,
                stack = o.optString("stack", "dual"),
                installServer = o.optBoolean("installServer", false),
                excludedApps = run {
                    val arr = o.optJSONArray("excludedApps")
                    if (arr == null) emptyList() else List(arr.length()) { arr.getString(it) }
                },
            )
        }
    }
}

fun List<Profile>.toJsonArray(): JSONArray = JSONArray().also { a -> forEach { a.put(it.toJson()) } }
