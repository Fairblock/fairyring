package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/cosmos/cosmos-sdk/client"
	// "github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/Fairblock/fairyring/x/pep/types"
)

var DefaultRelativePacketTimeoutTimestamp = uint64((time.Duration(10) * time.Minute).Nanoseconds())

// GetTxCmd returns the transaction commands for this module.
func GetTxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                        types.ModuleName,
		Short:                      fmt.Sprintf("%s transactions subcommands", types.ModuleName),
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}

	cmd.AddCommand(CmdSubmitEncryptedTx())
	cmd.AddCommand(cmdSignInner())
	cmd.AddCommand(CmdSubmitDecryptionKey())
	cmd.AddCommand(CmdRequestGeneralIdentity())
	cmd.AddCommand(CmdRequestGeneralDecryptionKey())
	cmd.AddCommand(CmdSubmitGeneralEncryptedTx())
	cmd.AddCommand(CmdRequestPrivateIdentity())
	cmd.AddCommand(CmdRequestPrivateDecryptionKey())
	cmd.AddCommand(CmdRegisterContract())
	cmd.AddCommand(CmdUnregisterContract())
	// this line is used by starport scaffolding # 1

	return cmd
}
