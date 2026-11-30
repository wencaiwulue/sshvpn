//go:build linux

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
		Servers: config.Servers,
		Search:  resolvConf.Search,
		Options: resolvConf.Options,
	})
}
