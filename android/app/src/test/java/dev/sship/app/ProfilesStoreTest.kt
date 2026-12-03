package dev.sship.app

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class ProfilesStoreTest {
    private lateinit var context: Application

    @Before
    fun setUp() {
        Dispatchers.setMain(UnconfinedTestDispatcher())
        context = ApplicationProvider.getApplicationContext()
        listOf("profiles.json", "current_profile").forEach { context.getFileStreamPath(it).delete() }
        runTest { ProfilesStore.load(context) }
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    @Test
    fun blankNameSurvivesSaveAndReload() = runTest {
        val saved = Profile(id = "legacy-blank-name", name = "", addr = "example.test:22", user = "alice")
        val added = add(saved)
        assertTrue("add failed: $added", added.isSuccess)

        ProfilesStore.load(context)

        val loaded = ProfilesStore.profiles.value.single()
        assertEquals(saved, loaded)
        assertEquals(saved.addr, loaded.displayName)
    }

    @Test
    fun addRejectsEveryBlankRequiredFieldWithStructuredErrors() = runTest {
        val valid = Profile(id = "valid-id", name = "display", addr = "example.test:22", user = "alice")
        val cases = listOf(
            ProfileField.ID to valid.copy(id = ""),
            ProfileField.ADDRESS to valid.copy(addr = ""),
            ProfileField.USER to valid.copy(user = ""),
        )

        for ((field, invalid) in cases) {
            val result = add(invalid)
            val error = result.exceptionOrNull() as? InvalidProfileException
            assertNotNull("blank $field was persisted", error)
            assertTrue(error!!.errors.any { it.field == field })
        }
        assertTrue(ProfilesStore.profiles.value.isEmpty())
    }

    @Test
    fun rejectedUpdateDoesNotReplaceDurableProfile() = runTest {
        val saved = Profile(id = "valid-id", name = "display", addr = "example.test:22", user = "alice")
        assertTrue(add(saved).isSuccess)

        val result = update(saved.copy(user = ""))

        val error = result.exceptionOrNull() as? InvalidProfileException
        assertNotNull("blank USER update was persisted", error)
        assertTrue(error!!.errors.any { it.field == ProfileField.USER })
        assertEquals(saved, ProfilesStore.profiles.value.single())
        ProfilesStore.load(context)
        assertEquals(saved, ProfilesStore.profiles.value.single())
    }

    private suspend fun add(profile: Profile): Result<Unit> {
        val result = CompletableDeferred<Result<Unit>>()
        ProfilesStore.add(context, profile) { result.complete(it) }
        return result.await()
    }

    private suspend fun update(profile: Profile): Result<Unit> {
        val result = CompletableDeferred<Result<Unit>>()
        ProfilesStore.update(context, profile) { result.complete(it) }
        return result.await()
    }
}
