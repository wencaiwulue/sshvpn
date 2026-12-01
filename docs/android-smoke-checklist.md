# sship Android on-device smoke checklist (manual, per release)

Run on a real arm64 device with a reachable SSH server running `sship server`.
Use the signed `sship-app_<tag>.apk`; an `app-release-unsigned.apk` is only a
build-check artifact and is not installable.

- [ ] Install `sship-app_<tag>.apk` (sideload; enable installs from the browser
  or file manager when Android prompts).
- [ ] Add a profile with the SSH address (`host:port`), username, and password
  or an imported private key. Tap **Connect** and explicitly approve Android's
  **VPN connection request** consent dialog.
- [ ] Confirm that status shows **Connected** and the foreground-service
  notification remains visible.
- [ ] Open a browser: an external IP echo site shows the SSH server's egress IP.
  It should differ from the device's normal mobile/Wi-Fi egress IP.
- [ ] Prove the no-PI raw-IP data path (not merely Connected): run real TCP over
  IPv4 and IPv6, a UDP exchange, and DNS resolution through the tunnel. Then
  repeat connect/disconnect several times and confirm no descriptor-reuse,
  bad-fd, or leaked-tunnel errors appear in Logs.
- [ ] Select PAC mode with an IP-based PAC. Confirm that a `DIRECT` rule reaches
  a local-network host while other traffic still egresses through the server.
- [ ] While a profile is still dialing SSH or reading remote DNS, tap
  **Disconnect** (or select and connect a different profile). Confirm the old
  attempt is cancelled promptly, its SSH session closes, and no stale Connected
  event or old-profile tunnel appears afterward.
- [ ] Turn airplane mode on and off. The app shows **Reconnecting**, then
  **Connected**. A persistent retriable failure stops after at most five
  reconnect attempts and shows **Failed** for manual retry.
- [ ] Enable sship as an **Always-on VPN** in Android Settings, reboot the
  device, and do not open MainActivity. Confirm the service loads the persisted
  selected profile (or the first profile if selection is absent), shows its
  foreground notification, reconnects, and passes TCP, UDP, and DNS traffic.
- [ ] While always-on VPN is enabled, revoke sship's VPN permission from Android
  Settings during both SSH preparation and Connected state. Confirm revocation
  stops the active engine, removes the tunnel, does not reconnect, and normal
  networking is restored.
- [ ] Tap **Disconnect** in the notification. Confirm that the TUN interface is
  torn down, status shows **Disconnected**, and normal device networking is
  fully restored.
- [ ] Open the **Logs** tab and confirm that it contains engine lines for SSH
  dialing, tunnel setup, forwarders, and any reconnect/failure diagnostics.
