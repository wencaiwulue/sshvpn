package cmds

import (
	"context"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sshvpn/pkg/config"
	"github.com/wencaiwulue/sshvpn/pkg/server"
)

func CmdServer() *cobra.Command {
	var listenAddr string
	var configPath string
	cmd := &cobra.Command{
		Use:   "server",
		Short: "run sshvpn server on the remote host",
		Long:  `run sshvpn server on the remote host`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.DefaultServerConfig()
			if configPath != "" {
				var err error
				cfg, err = config.LoadServerConfig(configPath)
				if err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("listen-addr") {
				cfg.ListenAddr = listenAddr
			}
			if err := cfg.Apply(); err != nil { // log level etc.
				return err
			}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			go func() {
				signals := make(chan os.Signal, 1)
				signal.Notify(signals, os.Kill, os.Interrupt)
				<-signals
				cancel()
			}()
			return server.Serve(ctx, cfg.ListenAddr)
		},
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&listenAddr, "listen-addr", config.DefaultServerListenAddr(), "listen address, loopback only by default")
	cmd.Flags().StringVar(&configPath, "config", "", "path to YAML config file")
	return cmd
}
