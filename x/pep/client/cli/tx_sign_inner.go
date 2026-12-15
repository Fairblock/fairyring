package cli

import (
	"fmt"
	"math"

	"github.com/Fairblock/fairyring/x/pep/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authclient "github.com/cosmos/cosmos-sdk/x/auth/client"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	"github.com/spf13/cobra"
)

func cmdSignInner() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sign-inner [file]",
		Short: "Sign an encrypted inner transaction offline using the next PEP nonce",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientCtx, err := client.GetClientTxContext(cmd)
			if err != nil {
				return err
			}
			clientCtx = clientCtx.WithOffline(true)
			if clientCtx.ChainID == "" {
				return fmt.Errorf("the execution chain ID is required")
			}
			factory, err := clienttx.NewFactoryCLI(clientCtx, cmd.Flags())
			if err != nil {
				return err
			}
			if factory.Sequence() == math.MaxUint64 {
				return fmt.Errorf("--sequence must be the next usable PEP nonce")
			}
			if factory.SignMode() != signing.SignMode_SIGN_MODE_UNSPECIFIED && factory.SignMode() != signing.SignMode_SIGN_MODE_DIRECT {
				return fmt.Errorf("PEP inner transactions require SIGN_MODE_DIRECT")
			}
			tx, err := authclient.ReadTxFromFile(clientCtx, args[0])
			if err != nil {
				return err
			}
			builder, err := clientCtx.TxConfig.WrapTxBuilder(tx)
			if err != nil {
				return err
			}
			extensions, ok := builder.(authtx.ExtensionOptionsTxBuilder)
			if !ok {
				return fmt.Errorf("transaction builder cannot set PEP extensions")
			}
			option, err := cdctypes.NewAnyWithValue(&types.ExtensionOptionEncryptedTx{Version: types.EncryptedTxVersion})
			if err != nil {
				return err
			}
			extensions.SetExtensionOptions(option)
			extensions.SetNonCriticalExtensionOptions()
			factory = factory.WithSignMode(signing.SignMode_SIGN_MODE_DIRECT)
			if err := authclient.SignTx(factory, clientCtx, clientCtx.GetFromName(), builder, true, true); err != nil {
				return err
			}
			encoded, err := clientCtx.TxConfig.TxJSONEncoder()(builder.GetTx())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
			return err
		},
	}
	flags.AddTxFlagsToCmd(cmd)
	cmd.MarkFlagRequired(flags.FlagFrom)
	cmd.MarkFlagRequired(flags.FlagAccountNumber)
	cmd.MarkFlagRequired(flags.FlagSequence)
	return cmd
}
