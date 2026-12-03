package main

import (
	"context"
	_ "net/http/pprof"
	"os"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/wencaiwulue/sship/cmd/sship/cmds"
)

func main() {
	cmd := NewTunnelCommand()
	logrus.SetLevel(logrus.DebugLevel) // Apply() refines per command
	cmd.AddCommand(
		cmds.CmdServer(),
		cmds.CmdClient(),
		cmds.CmdVersion(),
	)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		logrus.Error(err)
		os.Exit(1) // non-zero exit feeds systemd Restart=on-failure
	}
}

func NewTunnelCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "sship",
		Short: "connect to remote network",
		Long: `
      connect to remote network.
      `,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
}
