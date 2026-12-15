package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Fairblock/fairyring/app"
	peptypes "github.com/Fairblock/fairyring/x/pep/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

func TestPEPSignInnerCommand(t *testing.T) {
	originalDir := app.DefaultNodeHome
	dir := t.TempDir()
	app.DefaultNodeHome = dir
	t.Cleanup(func() { app.DefaultNodeHome = originalDir })
	root := NewRootCmd()

	registry := cdctypes.NewInterfaceRegistry()
	cryptocodec.RegisterInterfaces(registry)
	banktypes.RegisterInterfaces(registry)
	peptypes.RegisterInterfaces(registry)
	cdc := codec.NewProtoCodec(registry)
	kb, err := client.NewKeyringFromBackend(client.Context{}.WithCodec(cdc).WithHomeDir(dir).WithKeyringDir(dir), keyring.BackendTest)
	require.NoError(t, err)
	key, _, err := kb.NewMnemonic("alice", keyring.English, sdk.FullFundraiserPath, "", hd.Secp256k1)
	require.NoError(t, err)
	sender, err := key.GetAddress()
	require.NoError(t, err)

	txConfig := authtx.NewTxConfig(cdc, authtx.DefaultSignModes)
	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(banktypes.NewMsgSend(sender, sender, sdk.NewCoins(sdk.NewInt64Coin("ufair", 1)))))
	builder.SetGasLimit(200000)
	unsigned, err := txConfig.TxJSONEncoder()(builder.GetTx())
	require.NoError(t, err)
	path := filepath.Join(dir, "unsigned.json")
	require.NoError(t, os.WriteFile(path, unsigned, 0o600))

	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"tx", "pep", "sign-inner", path, "--from", "alice", "--home", dir,
		"--keyring-backend", "test", "--chain-id", "local", "--account-number", "0", "--sequence", "1"})
	require.NoError(t, svrcmd.Execute(root, "", dir))
	decoded, err := txConfig.TxJSONDecoder()(output.Bytes())
	require.NoError(t, err)
	opts := decoded.(ante.HasExtensionOptionsTx).GetExtensionOptions()
	require.Len(t, opts, 1)
	require.Equal(t, peptypes.EncryptedTxExtensionURL, opts[0].TypeUrl)
	require.EqualValues(t, peptypes.EncryptedTxVersion, opts[0].GetCachedValue().(*peptypes.ExtensionOptionEncryptedTx).Version)
	sigs, err := decoded.(authsigning.Tx).GetSignaturesV2()
	require.NoError(t, err)
	require.Len(t, sigs, 1)
	require.EqualValues(t, 1, sigs[0].Sequence)
	sig := sigs[0].Data.(*signing.SingleSignatureData)
	require.Equal(t, signing.SignMode_SIGN_MODE_DIRECT, sig.SignMode)
	signBytes, err := authsigning.GetSignBytesAdapter(context.Background(), txConfig.SignModeHandler(), sig.SignMode,
		authsigning.SignerData{ChainID: "local"}, decoded)
	require.NoError(t, err)
	require.True(t, sigs[0].PubKey.VerifySignature(signBytes, sig.Signature))
}
