package server

import (
	"context"
	"net"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sshvpn/pkg/netstack"
)

// Serve listens on listenAddr (loopback by default) and serves one yamux
// session per accepted connection. Returns on listener error or ctx cancel.
func Serve(ctx context.Context, listenAddr string) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	defer ln.Close()
	log.Infof("sshvpn server listening on %s", listenAddr)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		go serveConn(ctx, conn)
	}
}

func serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	session, err := netstack.ServeTunnel(conn)
	if err != nil {
		log.Errorf("yamux session: %v", err)
		return
	}
	defer session.Close()
	for {
		stream, err := session.Accept()
		if err != nil {
			log.Debugf("session ended: %v", err)
			return
		}
		go netstack.HandleStream(stream)
	}
}
