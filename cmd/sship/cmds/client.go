package cmds

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sship/pkg/client"
	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/driver"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/util"
)

func CmdClient() *cobra.Command {
	var configPath string
	var mode, stack, pacPath string
	var extraCIDR []string
	var port int
	var installServer bool
	var sshConf ssh.SshConfig

	cmd := &cobra.Command{
		Use:   "client",
		Short: "connect to remote network via ssh",
		PreRun: func(cmd *cobra.Command, args []string) {
			if !util.IsAdmin() {
				util.RunWithElevated()
				os.Exit(0)
			}
			if util.IsWindows() {
				driver.InstallWireGuardTunDriver()
			}
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.DefaultClientConfig()
			if configPath != "" {
				var err error
				cfg, err = config.LoadClientConfig(configPath)
				if err != nil {
					return err
				}
			}
			// flags override config file
			f := cmd.Flags()
			if f.Changed("mode") {
				cfg.Mode = mode
			}
			if f.Changed("pac") {
				cfg.PAC = pacPath
			}
			if f.Changed("stack") {
				cfg.Stack = stack
			}
			if f.Changed("extra-cidr") {
				cfg.ExtraCIDR = extraCIDR
			}
			if f.Changed("port") {
				cfg.Port = port
			}
			if f.Changed("ssh-addr") {
				cfg.SSH.Addr = sshConf.Addr
			}
			if f.Changed("ssh-username") {
				cfg.SSH.User = sshConf.User
			}
			if f.Changed("ssh-password") {
				cfg.SSH.Password = sshConf.Password
			}
			if f.Changed("ssh-keyfile") {
				cfg.SSH.Keyfile = sshConf.Keyfile
			}
			if f.Changed("ssh-alias") {
				cfg.SSH.ConfigAlias = sshConf.ConfigAlias
			}
			if f.Changed("gssapi-password") {
				cfg.SSH.GSSAPIPassword = sshConf.GSSAPIPassword
			}
			if f.Changed("gssapi-keytab") {
				cfg.SSH.GSSAPIKeytabConf = sshConf.GSSAPIKeytabConf
			}
			if f.Changed("gssapi-cache") {
				cfg.SSH.GSSAPICacheFile = sshConf.GSSAPICacheFile
			}
			if f.Changed("known-hosts-path") {
				cfg.SSH.KnownHostsPath = sshConf.KnownHostsPath
			}
			if f.Changed("insecure-skip-host-key-check") {
				cfg.SSH.InsecureSkipHostKeyCheck = sshConf.InsecureSkipHostKeyCheck
			}
			if cmd.Flags().Changed("install-server") {
				cfg.InstallServer = installServer
			}
			cfg.Version = Version // for --install-server release asset selection
			if err := cfg.Apply(); err != nil {
				return err
			}

			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			go func() {
				signals := make(chan os.Signal, 1)
				// SIGTERM must be handled so `systemctl stop/restart
				// sship-client` runs the deferred cleanup chain (TUN, routes,
				// resolv.conf restore). Without a SIGTERM handler the Go
				// runtime terminates the process immediately and skips every
				// defer, leaving /etc/resolv.conf pointing at the dead tunnel.
				signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
				<-signals
				cancel()
			}()
			defer func() { _ = driver.UninstallWireGuardTunDriver() }()
			return client.Connect(ctx, cfg)
		},
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&configPath, "config", "", "path to YAML config file")
	cmd.Flags().StringVar(&mode, "mode", string(config.ProxyTypeGlobal), "proxy mode: global or pac")
	cmd.Flags().StringVar(&pacPath, "pac", "", "PAC file path or URL (mode=pac)")
	cmd.Flags().StringVar(&stack, "stack", string(config.DualStack), "network stack: ipv4|ipv6|dual")
	cmd.Flags().StringArrayVar(&extraCIDR, "extra-cidr", []string{}, "extra CIDRs to route via VPN, eg --extra-cidr 192.168.0.0/24")
	cmd.Flags().IntVar(&port, "port", config.DefaultPort, "sship server port on the remote host")
	cmd.Flags().BoolVar(&installServer, "install-server", true, "auto-install and start the sship server on the remote host if it is not running (disable with --install-server=false)")
	addSshFlags(cmd, &sshConf)
	return cmd
}

func addSshFlags(cmd *cobra.Command, sshConf *ssh.SshConfig) {
	// for ssh jumper host
	cmd.Flags().StringVar(&sshConf.Addr, "ssh-addr", "", "Optional ssh jump server address to dial as <hostname>:<port>, eg: 127.0.0.1:22")
	cmd.Flags().StringVar(&sshConf.User, "ssh-username", "", "Optional username for ssh jump server")
	cmd.Flags().StringVar(&sshConf.Password, "ssh-password", "", "Optional password for ssh jump server")
	cmd.Flags().StringVar(&sshConf.Keyfile, "ssh-keyfile", "", "Optional file with private key for SSH authentication")
	cmd.Flags().StringVar(&sshConf.ConfigAlias, "ssh-alias", "", "Optional config alias with ~/.ssh/config for SSH authentication")
	cmd.Flags().StringVar(&sshConf.GSSAPIPassword, "gssapi-password", "", "GSSAPI password")
	cmd.Flags().StringVar(&sshConf.GSSAPIKeytabConf, "gssapi-keytab", "", "GSSAPI keytab file path")
	cmd.Flags().StringVar(&sshConf.GSSAPICacheFile, "gssapi-cache", "", "GSSAPI cache file path, use command `kinit -c /path/to/cache USERNAME@RELAM` to generate")
	cmd.Flags().StringVar(&sshConf.KnownHostsPath, "known-hosts-path", "", "known_hosts file path (default ~/.ssh/known_hosts)")
	cmd.Flags().BoolVar(&sshConf.InsecureSkipHostKeyCheck, "insecure-skip-host-key-check", false, "disable SSH host key verification (insecure)")
}
