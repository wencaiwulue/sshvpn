package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/serverinstall"
)

type transportActor struct {
	sshClient *gossh.Client
	session   *yamux.Session
	once      sync.Once
	err       error
}

func (t *transportActor) Close() error {
	t.once.Do(func() {
		if t.session != nil {
			t.err = errors.Join(t.err, t.session.Close())
		}
		if t.sshClient != nil {
			t.err = errors.Join(t.err, t.sshClient.Close())
		}
	})
	return t.err
}

type preparedTransport struct {
	transport *transportActor
	info      Info
	router    netstack.Router
	direct    netstack.DirectDialer
	mtu       uint32
}

func newPanicError(worker string, value any) error {
	return &lifecycle.PanicError{Worker: worker, Value: value, Stack: debug.Stack()}
}

func prepareTransport(ctx context.Context, cfg Config, protector SocketProtector) (result preparedTransport, err error) {
	var client *gossh.Client
	var session *yamux.Session
	defer func() {
		if value := recover(); value != nil {
			err = newPanicError("prepare", value)
		}
		if err == nil {
			return
		}
		if session != nil {
			err = errors.Join(err, session.Close())
		}
		if client != nil {
			err = errors.Join(err, client.Close())
		}
	}()

	if cfg.Mode != "" && cfg.Mode != string(config.ProxyTypeGlobal) && cfg.Mode != string(config.ProxyTypePAC) {
		return result, fmt.Errorf("invalid mode %q", cfg.Mode)
	}
	if cfg.MTU <= 0 {
		cfg.MTU = 1500
	}
	if cfg.Port <= 0 {
		cfg.Port = config.DefaultPort
	}
	sshCfg := cfg.SSH
	sshCfg.Dialer = NewProtectedDialer(protector)
	client, err = dialSSHRemote(ctx, &sshCfg, nil)
	if err != nil {
		return result, classifySshError(err)
	}
	closeCallbackDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(closeCallbackDone)
		_ = client.Close()
	})
	defer func() {
		if !stopCancel() {
			<-closeCallbackDone
		}
	}()
	if cfg.InstallServer {
		if err = serverinstall.Ensure(ctx, client, cfg.Port, cfg.Version); err != nil {
			return result, fmt.Errorf("install server: %w", err)
		}
	}
	stdout, errout, err := remoteRun(ctx, client, "cat /etc/resolv.conf", nil)
	if err != nil {
		return result, fmt.Errorf("read remote resolv.conf: %w: %s", err, errout)
	}
	resolvConf, err := dns.ClientConfigFromReader(bytes.NewReader(stdout))
	if err != nil {
		return result, fmt.Errorf("parse remote resolv.conf: %w", err)
	}
	remoteV6, err := probeV6(ctx, client)
	if err != nil {
		return result, err
	}
	router, err := newRouter(ctx, cfg.Mode, cfg.PAC)
	if err != nil {
		return result, err
	}
	session, err = openTunnel(client, fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	result = preparedTransport{
		transport: &transportActor{sshClient: client, session: session},
		info:      Info{DNSServers: append([]string(nil), resolvConf.Servers...), RemoteIPv6: remoteV6},
		router:    router, direct: protectedDirectDialer(protector), mtu: uint32(cfg.MTU),
	}
	return result, nil
}
