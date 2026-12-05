package dev.sship.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import dev.sship.mobile.Engine
import dev.sship.mobile.EventListener
import dev.sship.mobile.Mobile
import dev.sship.mobile.MobileConfig
import dev.sship.mobile.SocketProtector
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.IOException

class SshipVpnService : VpnService() {

    companion object {
        const val ACTION_CONNECT = "dev.sship.app.CONNECT"
        const val ACTION_DISCONNECT = "dev.sship.app.DISCONNECT"
        const val EXTRA_PROFILE = "profile"
        private const val CHANNEL_ID = "sship-vpn"
        private const val NOTIFICATION_ID = 1

        // The same MTU goes to VpnService.Builder.setMtu (the Android-side
        // authority — the app puts no caps on the system interface) and to
        // the engine (TUN device + gVisor link MTU): frames larger than
        // the device MTU are dropped silently by the kernel.
        // The fd path uses a no-PI adapter (raw IP, no netlink monitor and
        // no setMTU ioctl), so Builder.setMtu is the only MTU authority.
        private const val MTU = 1500

        // Reconnect policy: at most five total attempts with exponential
        // backoff 1s → 16s. Fresh connects are immediate; runtime drops delay
        // before each retry. Permanent failures return immediately.
        private const val BASE_BACKOFF_MS = 1_000L
        private const val MAX_BACKOFF_MS = 16_000L
        private const val MAX_ATTEMPTS = 5

        // The engine reports this reason when the session ended via Stop()
        // (user-initiated) — no reconnect for it.
        private const val REASON_STOPPED = "stopped"
    }

    // Confined dispatcher: engine/profile are touched from the connect loop,
    // teardown, and Go event callbacks. limitedParallelism(1) serializes active
    // state access; transitionMutex also serializes lifecycle transitions across
    // Stop suspension. Blocking JNI prepare calls run on Dispatchers.IO so
    // Disconnect/replacement Connect can run here and Stop the published
    // engine immediately rather than queueing behind SSH setup.
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default.limitedParallelism(1))
    private val transitionMutex = Mutex()

    private var engine: Engine? = null
    private var profile: Profile? = null
    private var connectJob: Job? = null
    // Changes only when a Connect/Disconnect cycle is replaced. TOFU updates
    // the mutable profile fields without changing this supersession token.
    private var connectGeneration = 0L

    // Protects the app's own sockets (SSH, PAC-direct) from being routed
    // into the VPN — the classic Android VPN routing loop. gomobile turns
    // the Go `error` return of the interface method into `throws
    // Exception`, so failures are thrown, not returned.
    private val protector = object : SocketProtector {
        override fun protect(fd: Int) {
            // Qualified: an unqualified protect(fd) would resolve to this
            // very method — the object's own member shadows the service's.
            if (!this@SshipVpnService.protect(fd)) {
                throw IOException("vpn protect failed for fd $fd")
            }
        }
    }

    // Callbacks arrive on a mobile-owned goroutine. Each connect cycle gets
    // its own listener so a dying engine cannot act on a newer cycle.
    private fun listenerFor(owner: Engine, p: Profile, generation: Long) = object : EventListener {
        override fun onConnected() { /* state handled in the connect flow */ }

        override fun onDisconnected(reason: String) {
            scope.launch { handleDisconnect(owner, p, generation, reason) }
        }
    }

    override fun onCreate() {
        super.onCreate()
        createChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_CONNECT -> {
                val raw = intent.getStringExtra(EXTRA_PROFILE)
                if (raw != null) {
                    val p = try {
                        Profile.fromJson(JSONObject(raw))
                    } catch (e: Exception) {
                        // Intent extras cross a process/service boundary and can
                        // be stale or corrupt. Never let schema/JSON exceptions
                        // escape onto Android's main thread.
                        val reason = "Invalid profile data; edit and save the profile again"
                        startAsForeground("Connection failed")
                        scope.launch { failConnect(reason) }
                        return START_NOT_STICKY
                    }
                    startAsForeground("Connecting… ${p.displayName}")
                    scope.launch { replaceConnectCycle(p) }
                } else {
                    startPersistedConnect()
                }
            }
            ACTION_DISCONNECT -> {
                scope.launch { disconnect() }
                return START_NOT_STICKY
            }
            else -> startPersistedConnect()
        }
        return START_STICKY
    }

    /**
     * Android's always-on lifecycle may start the service with a null intent or
     * without our app-authored extra, after boot or process death. ProfilesStore
     * is process-independent and can load directly without MainActivity.
     */
    private fun startPersistedConnect() {
        Mobile.addLog("app: system/always-on start; loading saved profile")
        startAsForeground("Connecting…")
        scope.launch {
            ProfilesStore.load(applicationContext)
            // load() selects the persisted current id and already falls back to
            // the first profile when that selection is missing or stale.
            val p = ProfilesStore.current()
            if (p == null) {
                val reason = "No saved profile is available for always-on VPN"
                VpnController.update(VpnState.Failed(reason))
                notify(reason)
                stopSelf()
                return@launch
            }
            notify("Connecting… ${p.displayName}")
            replaceConnectCycle(p)
        }
    }

    /** Runs only on the service's confined dispatcher. */
    private suspend fun replaceConnectCycle(p: Profile) {
        transitionMutex.withLock {
            // A new connect intent (profile switch, manual retry after Failed, or
            // always-on restart) supersedes whatever cycle is running.
            connectJob?.cancel()
            val generation = ++connectGeneration
            teardown()
            if (generation != connectGeneration) return@withLock
            profile = p
            connectJob = scope.launch { connectWithRetry(p, generation, resumed = false) }
        }
    }

    /** End a malformed-intent cycle without crashing or retrying stale data. */
    private suspend fun failConnect(reason: String) {
        transitionMutex.withLock {
            connectJob?.cancel()
            val generation = ++connectGeneration
            profile = null
            teardown()
            if (generation != connectGeneration) return@withLock
            VpnController.update(VpnState.Failed(reason))
            notify("Failed: $reason")
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    /** Runs only on the service's confined dispatcher. */
    private suspend fun disconnect() {
        Mobile.addLog("app: disconnect requested")
        transitionMutex.withLock {
            connectJob?.cancel()
            val generation = ++connectGeneration
            profile = null
            teardown()
            if (generation != connectGeneration) return@withLock
            VpnController.update(VpnState.Disconnected)
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    private fun isCurrentCycle(p: Profile, generation: Long): Boolean =
        profile?.id == p.id && connectGeneration == generation

    /**
     * The single reconnect loop. A fresh connect (`resumed = false`) tries
     * once immediately; after a drop (`resumed = true`) every attempt is
     * preceded by the backoff delay and a Reconnecting state. Authentication,
     * consent, refused connections, and permanent configuration failures break
     * out immediately — they do not self-heal; transient failures retry up to
     * [MAX_ATTEMPTS] total attempts with exponential backoff, then park in
     * Failed for a manual retry.
     */
    private suspend fun connectWithRetry(p: Profile, generation: Long, resumed: Boolean) {
        var attempt = 1
        var backoffMs = BASE_BACKOFF_MS
        var immediate = !resumed
        var last: Exception? = null
        while (attempt <= MAX_ATTEMPTS) {
            // A queued profile switch supersedes this loop even if its job
            // cancellation arrived while a blocking JNI call was in flight.
            // Host-key pinning only updates fields; it is not a profile switch.
            if (!isCurrentCycle(p, generation)) return
            val attemptProfile = profile ?: return
            if (immediate) {
                immediate = false
            } else {
                VpnController.update(VpnState.Reconnecting(attemptProfile.displayName, attempt))
                delay(backoffMs)
                backoffMs = minOf(backoffMs * 2, MAX_BACKOFF_MS)
                if (!isCurrentCycle(p, generation)) return
            }
            val err = connectOnce(attemptProfile, generation)
            if (err == null) return
            last = err
            Mobile.addLog("app: connect attempt $attempt failed: ${humanReason(err)}")
            if (!isRetriable(err)) break
            attempt++
        }
        if (!isCurrentCycle(p, generation)) return
        val reason = if (last == null || isRetriable(last)) {
            "reconnect failed after $MAX_ATTEMPTS attempts: ${last?.let { humanReason(it) } ?: "unknown error"}"
        } else {
            humanReason(last)
        }
        VpnController.update(VpnState.Failed(reason))
        notify("Failed: $reason")
    }

    /**
     * One full connect cycle: Prepare (SSH dial, sockets protected) →
     * VpnService.Builder → establish → Start. Returns null on success
     * (state == Connected) or the failure exception for the caller to
     * classify.
     */
    private suspend fun connectOnce(p: Profile, generation: Long): Exception? {
        VpnController.update(VpnState.Preparing(p.displayName))
        val eng = Engine()
        // Publish before the blocking bridge call: disconnect/revoke and a
        // replacement profile must be able to Stop this exact engine. The
        // engine reference is this cycle's stale-result token.
        engine = eng
        var fd: ParcelFileDescriptor? = null
        try {
            val dns = withContext(Dispatchers.IO) {
                eng.prepare(mobileConfig(p), protector)
            }
            // A superseded/cancelled cycle must not proceed to establish,
            // even if Prepare returned successfully after Stop was requested.
            currentCoroutineContext().ensureActive()
            if (engine !== eng || !isCurrentCycle(p, generation)) {
                throw CancellationException("VPN connect cycle superseded")
            }
            val activeProfile = trustHostKeyOnFirstUse(p, eng)
            if (engine === eng && isCurrentCycle(p, generation)) {
                // Keep reconnects in this service session pinned too; the durable
                // store was already updated by trustHostKeyOnFirstUse.
                profile = activeProfile
            }
            currentCoroutineContext().ensureActive()
            if (engine !== eng || !isCurrentCycle(p, generation)) {
                throw CancellationException("VPN connect cycle superseded")
            }
            VpnController.update(VpnState.Connecting(activeProfile.displayName))
            // IP-version selection (per profile) + server capability fallback:
            // a server without IPv6 (common on IPv4-only VPSes) cannot reach
            // v6 targets at all — dual-stack silently degrades to IPv4-only
            // instead of black-holing v6 flows; an explicit ipv6-only profile
            // is rejected as unworkable.
            val effectiveStack = when {
                activeProfile.stack == "ipv6" && !eng.remoteIPv6() ->
                    return IOException("server has no IPv6 connectivity; ipv6-only mode cannot work")
                activeProfile.stack == "dual" && !eng.remoteIPv6() -> {
                    dev.sship.mobile.Mobile.addLog("app: server has no IPv6 connectivity; using IPv4 only")
                    "ipv4"
                }
                else -> activeProfile.stack
            }
            val builder = Builder()
                .setSession("sship")
                .setMtu(MTU)
                .apply {
                    if (effectiveStack != "ipv6") addAddress("223.253.0.1", 32)
                    if (effectiveStack != "ipv4") addAddress("efff:ffff:ffff:ffff:ffff:ffff:ffff:8888", 128)
                }
                .apply {
                    if (effectiveStack != "ipv6") addRoute("0.0.0.0", 0)
                    if (effectiveStack != "ipv4") addRoute("::", 0)
                }
                .addDisallowedApplication(packageName)
                .apply {
                    // Per-app VPN bypass: excluded packages (e.g. banking apps
                    // that refuse to work behind a VPN) route entirely outside
                    // the tunnel — this is what makes Alipay stop warning.
                    activeProfile.excludedApps.forEach { addDisallowedApplication(it) }
                }
                .setConfigureIntent(
                    PendingIntent.getActivity(
                        this, 0, Intent(this, MainActivity::class.java),
                        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
                    )
                )
            // prepare returns the remote resolv.conf servers, comma-joined
            // (gomobile cannot bind []string).
            dns.split(',').map { it.trim() }.filter { it.isNotEmpty() }
                .forEach { builder.addDnsServer(it) }
            fd = builder.establish() ?: run {
                // Permission denied: no fd exists, but the SSH session the
                // prepare phase opened must be released too.
                cleanupFailedCycle(eng, null)
                return VpnPermissionDeniedException()
            }
            // Transfer the original descriptor to Go before every Start call.
            // From detachFd onward Go closes it on constructor/Start failure and
            // owns it on success; Kotlin retains no closeable raw-fd wrapper.
            val rawFd = fd.detachFd()
            fd = null
            eng.start(rawFd, MTU, listenerFor(eng, activeProfile, generation))
            currentCoroutineContext().ensureActive()
            engine = eng
            VpnController.update(VpnState.Connected(activeProfile.displayName, System.currentTimeMillis()))
            Mobile.addLog("app: VPN connected")
            notify("Connected · ${activeProfile.displayName}")
            return null
        } catch (ce: CancellationException) {
            cleanupFailedCycle(eng, fd)
            throw ce
        } catch (e: Exception) {
            cleanupFailedCycle(eng, fd)
            return e
        }
    }

    /** Persist the first accepted key so every later connection must match it. */
    private suspend fun trustHostKeyOnFirstUse(p: Profile, eng: Engine): Profile {
        if (p.hostKeyPin.isNotEmpty()) return p
        val fingerprint = eng.hostKeyFingerprint()
        if (fingerprint.isEmpty()) {
            throw IOException("SSH host key fingerprint unavailable after connect")
        }
        // TOFU: trust this first accepted host key only after Prepare succeeds.
        // Merge into the latest generation instead of replacing the profile
        // from this potentially stale pre-Prepare snapshot.
        return ProfilesStore.mergeHostKeyPin(
            applicationContext, p.id, p.generation, fingerprint,
        ).fold(
            onSuccess = { pinned ->
                Mobile.addLog("app: pinned SSH host key $fingerprint for profile ${p.displayName}")
                pinned
            },
            onFailure = { throw it },
        )
    }

    /**
     * Stop a failed/cancelled cycle. The wrapper is closed only if Start was
     * never entered; a detached descriptor is exclusively owned and closed by
     * Go, including every Go error path.
     */
    private suspend fun cleanupFailedCycle(eng: Engine, fd: ParcelFileDescriptor?) {
        withContext(NonCancellable) {
            transitionMutex.withLock {
                // Idempotent: cancels the session context (aborts an in-flight
                // dial) and releases partially-prepared SSH/tunnel resources.
                if (engine === eng) engine = null
                stopEngine(eng)
                runCatching { fd?.close() }
            }
        }
    }

    /**
     * The engine reported tunnel death (since Task 6 N3 a single failed
     * tun.Write ends the session with "link closed"). Reconnect through
     * the same single loop — unless the user stopped it.
     */
    private suspend fun handleDisconnect(
        owner: Engine,
        disconnectedProfile: Profile,
        generation: Long,
        reason: String,
    ) {
        // Ignore a late Done event from an engine superseded by Connect,
        // Disconnect, Revoke, or a failed attempt. Check before tracking this
        // coroutine so a stale callback cannot replace the current connectJob.
        val p = transitionMutex.withLock {
            if (engine !== owner || !isCurrentCycle(disconnectedProfile, generation)) {
                return@withLock null
            }
            connectJob = currentCoroutineContext()[Job]
            val current = profile ?: return@withLock null
            teardown()
            if (!isCurrentCycle(current, generation)) return@withLock null
            if (reason == REASON_STOPPED) return@withLock null // user-initiated Stop — no reconnect
            current
        } ?: return
        // Do not hold the transition lock through retries: a later command must
        // be able to cancel this job and supersede its generation.
        connectWithRetry(p, generation, resumed = true)
    }

    private suspend fun stopEngine(target: Engine?) {
        if (target == null) return
        withContext(NonCancellable + Dispatchers.IO) {
            runCatching { target.stop() }
                .onFailure { Mobile.addLog("app: stop failed: ${it.message}") }
        }
    }

    /** Stop the active engine. Go exclusively owns and closes a detached fd. */
    private suspend fun teardown() {
        val old = engine
        engine = null
        stopEngine(old)
    }

    private fun mobileConfig(p: Profile): MobileConfig = MobileConfig().apply {
        setAddr(p.addr)
        setUser(p.user)
        setPassword(p.password)
        setKeyfile(p.keyfilePath)
        setHostKeyPin(p.hostKeyPin)
        setMode(p.mode)
        setPac(p.pac)
        setPort(p.port)
        setStack(p.stack)
        setInstallServer(p.installServer)
        // dev builds use "latest" → the newest release tag is resolved.
        setVersion("latest")
        // Same value the Builder got: the gVisor link MTU must match the
        // system interface MTU.
        setMTU(MTU)
    }

    internal fun humanReason(e: Exception): String {
        val msg = e.message ?: e.toString()
        return when {
            e is ProfileGenerationMismatchException ->
                "Profile changed while connecting; reconnect to use the latest settings"
            e is ProfileNotFoundException ->
                "Profile was deleted while connecting; reconnect with another saved profile"
            e is VpnPermissionDeniedException -> VPN_CONSENT_GUIDANCE
            isAuthFailure(msg) -> "Authentication failed — check the password or key"
            msg.contains("connect: connection refused", ignoreCase = true) ->
                "Server unreachable — is sship server running?"
            msg.contains("dial tcp", ignoreCase = true) ->
                "Cannot reach the SSH server — check address and network"
            else -> msg
        }
    }

    private fun isAuthFailure(msg: String): Boolean =
        msg.contains("unable to authenticate", ignoreCase = true) ||
            msg.contains("authentication failed", ignoreCase = true) ||
            (msg.contains("ssh: handshake", ignoreCase = true) &&
                (msg.contains("password", ignoreCase = true) ||
                    msg.contains("publickey", ignoreCase = true)))

    // Permanent authentication, consent, and local configuration failures do
    // not self-heal. Transient network/tunnel failures use the bounded backoff.
    internal fun isRetriable(e: Exception): Boolean {
        // The merge failed against an edited/deleted store generation. Retrying
        // would reuse this cycle's unchanged stale snapshot and can never heal.
        if (e is ProfileGenerationMismatchException || e is ProfileNotFoundException) return false
        if (e is VpnPermissionDeniedException) return false
        val msg = e.message ?: return false
        if (isAuthFailure(msg)) return false
        val permanentMarkers = listOf(
            "connect: connection refused",
            "ssh config invalid",
            "cannot resolve SSH key file path",
            "cannot read SSH key file",
            "cannot parse SSH key file",
            "parse PAC ",
            "invalid mode ",
            "remote DNS is loopback-only",
            "host key changed",
            "no such host",
            "missing port in address",
            "too many colons in address",
        )
        return permanentMarkers.none { msg.contains(it, ignoreCase = true) }
    }

    private class VpnPermissionDeniedException : IOException("VPN permission denied")

    private fun startAsForeground(text: String) {
        val n = buildNotification(text)
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIFICATION_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(NOTIFICATION_ID, n)
        }
    }

    private fun notify(text: String) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.notify(NOTIFICATION_ID, buildNotification(text))
    }

    private fun buildNotification(text: String): Notification {
        val stopIntent = PendingIntent.getService(
            this, 1,
            Intent(this, SshipVpnService::class.java).setAction(ACTION_DISCONNECT),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return Notification.Builder(this, CHANNEL_ID)
            .setContentTitle("sship")
            .setContentText(text)
            .setSmallIcon(android.R.drawable.ic_lock_lock)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(null, "Disconnect", stopIntent).build())
            .build()
    }

    private fun createChannel() {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_ID, "VPN status", NotificationManager.IMPORTANCE_LOW)
        )
    }

    override fun onDestroy() {
        // Do not cancel the scope before scheduling its final cleanup: the
        // cleanup coroutine cancels the scope after teardown completes.
        connectJob?.cancel()
        scope.launch {
            withContext(NonCancellable) {
                transitionMutex.withLock {
                    connectGeneration++
                    profile = null
                    teardown()
                }
            }
            scope.cancel()
        }
        super.onDestroy()
    }

    override fun onRevoke() {
        scope.launch { disconnect() }
    }
}
