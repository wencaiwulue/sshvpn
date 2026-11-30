package driver

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sshvpn/pkg/driver/openvpn"
	"github.com/wencaiwulue/sshvpn/pkg/driver/wintun"
)

func InstallTunTapDriver() {
	if err := retryOnError(func() error {
		return openvpn.Install()
	}); err != nil {
		log.Warn(err)
	}
}

func InstallWireGuardTunDriver() {
	if err := retryOnError(func() error {
		return wintun.InstallWintunDriver()
	}); err != nil {
		log.Warn(err)
	}
}

func UninstallWireGuardTunDriver() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	filename := filepath.Join(filepath.Dir(executable), "wintun.dll")
	return os.Remove(filename)
}

func UninstallTunTapDriver() {
	filepath.VolumeName("C")
	path := filepath.Join(getDiskName()+":\\", "Program Files", "TAP-Windows", "Uninstall.exe")
	cmd := exec.Command(path, "/S")
	b, e := cmd.CombinedOutput()
	if e != nil {
		log.Warn(e)
	}
	log.Info(string(b))
}

func getDiskName() string {
	for _, drive := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		f, err := os.Open(string(drive) + ":\\")
		if err == nil {
			_ = f.Close()
			return string(drive)
		}
	}
	return ""
}

// retryOnError retries fn up to 5 times with a short backoff, mirroring
// k8s.io/client-go/util/retry.DefaultRetry semantics without the k8s dependency.
func retryOnError(fn func() error) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = fn(); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i) * 100 * time.Millisecond)
	}
	return err
}
