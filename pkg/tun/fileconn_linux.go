//go:build linux

/* SPDX-License-Identifier: MIT
 * Copyright (C) 2017-2022 WireGuard LLC. All Rights Reserved.
 * No-PI fd adapter derived from wireguard-go's NativeTun implementation.
 */

package tun

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
	wgtun "golang.zx2c4.com/wireguard/tun"
)

const fileIfReqSize = unix.IFNAMSIZ + 64

// noPIFileDevice is the narrow, unmonitored subset of wireguard-go's NativeTun
// used by VpnService. Unlike CreateUnmonitoredTUNFromFD, every error after
// os.NewFile returns through our owner, so Close clears the finalizer before
// the descriptor number can be reused. Reads/writes are the pinned nopi=true
// branches verbatim: raw IP at the caller-provided offset, no four-byte PI.
type noPIFileDevice struct {
	tunFile   *os.File
	name      string
	events    chan wgtun.Event
	closeOnce sync.Once
}

var _ wgtun.Device = (*noPIFileDevice)(nil)

func newNoPIFileDevice(fd int) (wgtun.Device, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		// No os.File exists yet, so this is the sole owner and finalizers are
		// not involved on this early error path.
		_ = unix.Close(fd)
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "/dev/tun")
	dev := &noPIFileDevice{tunFile: file, events: make(chan wgtun.Event, 5)}
	name, err := dev.nameSlow()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	dev.name = name
	return dev, nil
}

func (d *noPIFileDevice) File() *os.File { return d.tunFile }

func (d *noPIFileDevice) Read(buf []byte, offset int) (int, error) {
	n, err := d.tunFile.Read(buf[offset:])
	if errors.Is(err, syscall.EBADFD) {
		err = os.ErrClosed
	}
	return n, err
}

func (d *noPIFileDevice) Write(buf []byte, offset int) (int, error) {
	n, err := d.tunFile.Write(buf[offset:])
	if errors.Is(err, syscall.EBADFD) {
		err = os.ErrClosed
	}
	return n, err
}

func (d *noPIFileDevice) Flush() error { return nil }

func (d *noPIFileDevice) Name() (string, error) { return d.name, nil }

func (d *noPIFileDevice) nameSlow() (string, error) {
	sysconn, err := d.tunFile.SyscallConn()
	if err != nil {
		return "", err
	}
	var ifr [fileIfReqSize]byte
	var errno syscall.Errno
	err = sysconn.Control(func(fd uintptr) {
		_, _, errno = unix.Syscall(
			unix.SYS_IOCTL,
			fd,
			uintptr(unix.TUNGETIFF),
			uintptr(unsafe.Pointer(&ifr[0])),
		)
	})
	if err != nil {
		return "", fmt.Errorf("failed to get name of TUN device: %w", err)
	}
	if errno != 0 {
		return "", fmt.Errorf("failed to get name of TUN device: %w", errno)
	}
	return unix.ByteSliceToString(ifr[:]), nil
}

func (d *noPIFileDevice) MTU() (int, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = unix.Close(fd) }()
	var ifr [fileIfReqSize]byte
	copy(ifr[:], d.name)
	_, _, errno := unix.Syscall(
		unix.SYS_IOCTL,
		uintptr(fd),
		uintptr(unix.SIOCGIFMTU),
		uintptr(unsafe.Pointer(&ifr[0])),
	)
	if errno != 0 {
		return 0, fmt.Errorf("failed to get MTU of TUN device: %w", errno)
	}
	return int(*(*int32)(unsafe.Pointer(&ifr[unix.IFNAMSIZ]))), nil
}

func (d *noPIFileDevice) Events() chan wgtun.Event { return d.events }

func (d *noPIFileDevice) Close() error {
	var err error
	d.closeOnce.Do(func() {
		close(d.events)
		err = d.tunFile.Close()
	})
	return err
}

// NewFileConn wraps an established raw-IP VpnService fd in the CLI's net.Conn
// wrapper. Go's android GOOS also satisfies this linux build constraint. The
// Builder configures addressing and MTU. The supplied MTU is retained as the
// packet-size limit, but no setMTU ioctl or netlink monitor is involved. Real
// traffic verification is the documented on-device smoke-test boundary.
func NewFileConn(fd int, mtu int) (net.Conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("invalid tun fd %d", fd)
	}
	dev, err := newNoPIFileDevice(fd)
	if err != nil {
		return nil, fmt.Errorf("tun from fd %d: %w", fd, err)
	}
	return &tunConn{ifce: dev, mtu: mtu, addr: &net.IPAddr{}, addr6: &net.IPAddr{}}, nil
}
