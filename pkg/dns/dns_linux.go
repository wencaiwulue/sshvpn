//go:build linux && !android

package dns

import (
	"context"
	"net"

	"github.com/miekg/dns"
)

func GetDnsServers(ctx context.Context, device *net.Interface) (*dns.ClientConfig, error) {
	content, err := ReadResolvConf()
	if err != nil {
		return nil, err
	}
	resolvConf, err := ParseResolvConf(content)
	if err != nil {
		return nil, err
	}
	return &dns.ClientConfig{
		Servers: resolvConf.Servers,
		Search:  resolvConf.Search,
	}, nil
}

func SetDnsServers(ctx context.Context, config dns.ClientConfig, device *net.Interface) error {
	content, err := ReadResolvConf()
	if err != nil {
		return err
	}
	resolvConf, err := ParseResolvConf(content)
	if err != nil {
		return err
	}
	return WriteResolvConf(&ResolvConf{
		// Drop loopback nameservers (127.0.0.0/8, ::1) before writing: they
		// are local stub resolvers (e.g. systemd-resolved's 127.0.0.53) that
		// would be self-referential in the written file.
		Servers: FilterLoopbackServers(config.Servers),
		Search:  resolvConf.Search,
		Options: resolvConf.Options,
	})
}
