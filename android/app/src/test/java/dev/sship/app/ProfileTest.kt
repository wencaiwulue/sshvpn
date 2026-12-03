package dev.sship.app

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class ProfileTest {
    @Test
    fun blankDisplayNameRoundTripsForConnectAndFallsBackToAddress() {
        val saved = Profile(id = "profile-id", name = "", addr = "example.test:22", user = "alice")

        val connectProfile = Profile.fromJson(JSONObject(saved.toJson().toString()))

        assertEquals(saved, connectProfile)
        assertEquals(saved.addr, connectProfile.displayName)
    }
}
