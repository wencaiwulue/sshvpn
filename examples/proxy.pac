// Example PAC for sshvpn split routing.
// NOTE: routing decisions see the destination *IP* (DNS is resolved via the
// tunnel), so write IP-based rules; domain rules only match when the client
// resolves locally.
function FindProxyForURL(url, host) {
  // RFC1918 goes direct
  if (isInNet(host, "192.168.0.0", "255.255.0.0")) return "DIRECT";
  if (isInNet(host, "10.0.0.0", "255.0.0.0")) return "DIRECT";
  // everything else through the VPN
  return "PROXY sshvpn";
}
