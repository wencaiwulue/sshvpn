package client

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/containernetworking/cni/pkg/types"
	"github.com/miekg/dns"
	miekgdns "github.com/miekg/dns"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"github.com/wencaiwulue/kubevpn/v2/pkg/core"
	pkgtun "github.com/wencaiwulue/kubevpn/v2/pkg/tun"
	pkgutil "github.com/wencaiwulue/kubevpn/v2/pkg/util"

	"github.com/wencaiwulue/tlstunnel/pkg/config"
	pkgdns "github.com/wencaiwulue/tlstunnel/pkg/dns"
	"github.com/wencaiwulue/tlstunnel/pkg/tun"
	"github.com/wencaiwulue/tlstunnel/pkg/util"
)

func Connect(ctx context.Context, CIDRs []types.Route, conf pkgutil.SshConfig, mode config.ProxyMode, stackType config.StackType) error {
	remoteDnsConfig, err := GetRemoteDnsConfig(conf)
	if err != nil {
		return err
	}
	for _, server := range remoteDnsConfig.Servers {
		CIDRs = append(CIDRs, types.Route{Dst: net.IPNet{IP: net.ParseIP(server), Mask: util.GetMask(net.ParseIP(server))}})
	}
	remoteServer := util.GetServer(*remoteDnsConfig)
	tunConf := pkgtun.Config{
		MTU:    1500,
		Routes: CIDRs,
	}
	switch stackType {
	case config.SingleStackIPv4:
		tunConf.Addr = config.Addr4
	case config.SingleStackIPv6:
		tunConf.Addr6 = config.Addr6
	case config.DualStack:
		tunConf.Addr = config.Addr4
		tunConf.Addr6 = config.Addr6
	}
	listener, err := pkgtun.Listener(tunConf)
	if err != nil {
		return err
	}
	defer listener.Close()
	tunConn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer tunConn.Close()
	addr := listener.Addr().(*net.IPAddr)
	device, err := pkgutil.GetTunDevice(addr.IP)
	if err != nil {
		return err
	}
	servers, err := pkgdns.GetDnsServers(ctx, device)
	if err != nil {
		return err
	}
	localServer := util.GetServer(*servers)
	if mode == config.ProxyModeSplit {
		remoteDnsConfig.Servers = []string{"127.0.0.1"}
		remoteDnsConfig.Port = strconv.Itoa(53)
	}
	err = pkgdns.Append(ctx, *remoteDnsConfig, device)
	if err != nil {
		return err
	}
	defer func() {
		err := pkgdns.Remove(context.Background(), *remoteDnsConfig, device)
		if err != nil {
			log.Error(err)
		}
	}()
	tcpAddr, udpAddr, err := GetForwardAddr(ctx, conf)
	if err != nil {
		return err
	}
	endpoint := tun.NewTunEndpoint(ctx, tunConn, uint32(tunConf.MTU))
	var afterForwardFunc = func(msg *miekgdns.Msg) {
		PeekDNSMsg(device.Name, msg)
	}
	go SetupLocalDNSServer(ctx, mode, afterForwardFunc, remoteServer, localServer)
	core.GvisorTCPForwardAddr = tcpAddr
	core.GvisorUDPForwardAddr = udpAddr
	stack := core.NewStack(ctx, endpoint)
	go stack.Wait()

	log.Infof("you can use VPN now~")
	<-ctx.Done()
	return ctx.Err()
}

func SetupLocalDNSServer(ctx context.Context, mode config.ProxyMode, afterForwardFunc func(dns *miekgdns.Msg), remoteServer, localServer string) {
	// www.youtube.com. --> youtube.com
	var needForward = func(domain string) bool {
		domain = strings.TrimPrefix(strings.TrimSuffix(domain, "."), "www.")
		if mode == config.ProxyModeSplit && util.Set.Has(domain) {
			return true
		}
		return false
	}
	address := "localhost:53"
	for ctx.Err() == nil {
		err := pkgdns.ListenAndServe("udp", address, localServer, remoteServer, needForward, afterForwardFunc)
		if err != nil {
			log.Errorf("failed to setup dns server: %v", err)
		}
		time.Sleep(time.Second * 5)
	}
}

func GetForwardAddr(ctx context.Context, conf pkgutil.SshConfig) (string, string, error) {
	tcpPort, err := pkgutil.GetAvailableTCPPortOrDie()
	if err != nil {
		return "", "", err
	}
	udpPort, err := pkgutil.GetAvailableUDPPortOrDie()
	if err != nil {
		return "", "", err
	}

	portPair := []string{
		fmt.Sprintf("%d:%d", tcpPort, config.TCPPort),
		fmt.Sprintf("%d:%d", udpPort, config.UDPPort),
	}
	err = PortMap(ctx, &conf, portPair)
	if err != nil {
		return "", "", err
	}
	tcpAddr := fmt.Sprintf("tcp://127.0.0.1:%d", tcpPort)
	udpAddr := fmt.Sprintf("tcp://127.0.0.1:%d", udpPort)
	return tcpAddr, udpAddr, nil
}

func GetRemoteDnsConfig(conf pkgutil.SshConfig) (*dns.ClientConfig, error) {
	client, err := pkgutil.DialSshRemote(&conf)
	if err != nil {
		return nil, err
	}
	stdout, errout, err := pkgutil.RemoteRun(client, "cat /etc/resolv.conf", nil)
	if err != nil {
		return nil, errors.Wrap(err, string(errout))
	}
	resolvConf, err := dns.ClientConfigFromReader(bytes.NewBufferString(string(stdout)))
	if err != nil {
		return nil, errors.Wrap(err, string(stdout))
	}
	return resolvConf, nil
}

// PortMap PortPair is local:remote
func PortMap(ctx context.Context, conf *pkgutil.SshConfig, portPair []string) error {
	for _, s := range portPair {
		ports := strings.Split(s, ":")
		if len(ports) != 2 {
			return fmt.Errorf("port pair %s is invalid", s)
		}
		local, err := netip.ParseAddrPort(net.JoinHostPort("127.0.0.1", ports[0]))
		if err != nil {
			return err
		}
		var remote netip.AddrPort
		remote, err = netip.ParseAddrPort(net.JoinHostPort("127.0.0.1", ports[1]))
		if err != nil {
			return err
		}
		err = pkgutil.PortMapUntil(ctx, conf, remote, local)
		if err != nil {
			return err
		}
	}
	return nil
}

func PeekDNSMsg(tunName string, dns *miekgdns.Msg) {
	if dns == nil {
		return
	}
	for _, rr := range dns.Answer {
		switch a := rr.(type) {
		case *miekgdns.A:
			if ip := a.A; ip != nil && !ip.IsLoopback() {
				AddRoute(tunName, ip, a.Hdr.Name)
			}
		case *miekgdns.AAAA:
			if ip := a.AAAA; ip != nil && !ip.IsLoopback() {
				AddRoute(tunName, ip, a.Hdr.Name)
			}
		}
	}
}

func AddRoute(tunName string, ip net.IP, domain string) {
	log.Debugf("Name: %s --> IP: %s", domain, ip.String())
	err := pkgtun.AddRoutes(tunName, types.Route{
		Dst: net.IPNet{
			IP:   ip,
			Mask: util.GetMask(ip),
		},
		GW: nil,
	})
	if err != nil {
		log.Warnf("failed to add to route: %v", err)
	}
}
