package app_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"testing"

	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/log"
	distibe "github.com/FairBlock/DistributedIBE"
	enc "github.com/FairBlock/DistributedIBE/encryption"
	"github.com/Fairblock/fairyring/app"
	commontypes "github.com/Fairblock/fairyring/x/common/types"
	peptypes "github.com/Fairblock/fairyring/x/pep/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	"github.com/drand/kyber"
	bls "github.com/drand/kyber-bls12381"
	"github.com/stretchr/testify/require"
)

const (
	replayChain   = "pep-replay-test"
	replayDenom   = "ufair"
	replayGas     = uint64(200_000)
	replayDeposit = int64(300_000)
	replayFee     = int64(400_000)
)

type pepFixture struct {
	t          *testing.T
	app        *app.App
	ctx        sdk.Context
	config     client.TxConfig
	key        *secp256k1.PrivKey
	sender     sdk.AccAddress
	receiver   sdk.AccAddress
	master     kyber.Scalar
	publicKey  kyber.Point
	nextHeight uint64
	fee        int64
}

func newPEPFixture(t *testing.T, minGas string) *pepFixture {
	t.Helper()
	db := dbm.NewMemDB()
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	opts := simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}
	a, err := app.New(log.NewNopLogger(), db, nil, true, opts,
		baseapp.SetChainID(replayChain), baseapp.SetMinGasPrices(minGas))
	require.NoError(t, err)
	ctx := a.NewUncachedContext(false, cmtproto.Header{Height: 10, ChainID: replayChain}).
		WithExecMode(sdk.ExecModeFinalize).WithIsSigverifyTx(true)
	require.NoError(t, a.AccountKeeper.Params.Set(ctx, authtypes.DefaultParams()))
	require.NoError(t, a.BankKeeper.SetParams(ctx, banktypes.DefaultParams()))
	require.NoError(t, a.PepKeeper.SetParams(ctx, peptypes.DefaultParams()))
	a.PepKeeper.SetLastExecutedHeight(ctx, "0")
	a.PepKeeper.SetLatestHeight(ctx, "0")

	key := secp256k1.GenPrivKey()
	sender := sdk.AccAddress(key.PubKey().Address())
	account := a.AccountKeeper.NewAccountWithAddress(ctx, sender)
	// The normal account sequence deliberately equals the initial PEP nonce.
	require.NoError(t, account.SetSequence(1))
	a.AccountKeeper.SetAccount(ctx, account)
	funds := sdk.NewCoins(sdk.NewInt64Coin(replayDenom, 10_000_000))
	require.NoError(t, a.BankKeeper.MintCoins(ctx, minttypes.ModuleName, funds))
	require.NoError(t, a.BankKeeper.SendCoinsFromModuleToAccount(ctx, minttypes.ModuleName, sender, funds))
	a.AccountKeeper.GetModuleAccount(ctx, peptypes.ModuleName)
	a.AccountKeeper.GetModuleAccount(ctx, authtypes.FeeCollectorName)

	suite := bls.NewBLS12381Suite()
	master := suite.G1().Scalar().SetInt64(42)
	pub := suite.G1().Point().Mul(master, nil)
	pubBytes, err := pub.MarshalBinary()
	require.NoError(t, err)
	a.PepKeeper.SetActivePubkey(ctx, commontypes.ActivePublicKey{PublicKey: hex.EncodeToString(pubBytes)})
	return &pepFixture{
		t: t, app: a, ctx: ctx, config: authtx.NewTxConfig(a.AppCodec(), authtx.DefaultSignModes),
		key: key, sender: sender, receiver: sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()),
		master: master, publicKey: pub, fee: replayFee,
	}
}

func (f *pepFixture) bankSend() sdk.Msg {
	return banktypes.NewMsgSend(f.sender, f.receiver, sdk.NewCoins(sdk.NewInt64Coin(replayDenom, 7)))
}

func (f *pepFixture) option(version uint32) *cdctypes.Any {
	f.t.Helper()
	option, err := cdctypes.NewAnyWithValue(&peptypes.ExtensionOptionEncryptedTx{Version: version})
	require.NoError(f.t, err)
	return option
}

func (f *pepFixture) sign(msg sdk.Msg, nonce uint64, options ...*cdctypes.Any) authtx.ExtensionOptionsTxBuilder {
	f.t.Helper()
	builder := f.config.NewTxBuilder().(authtx.ExtensionOptionsTxBuilder)
	require.NoError(f.t, builder.SetMsgs(msg))
	builder.SetGasLimit(replayGas)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(replayDenom, f.fee)))
	builder.SetExtensionOptions(options...)
	const mode = signing.SignMode_SIGN_MODE_DIRECT
	empty := signing.SignatureV2{PubKey: f.key.PubKey(), Sequence: nonce, Data: &signing.SingleSignatureData{SignMode: mode}}
	require.NoError(f.t, builder.SetSignatures(empty))
	signer := authsigning.SignerData{
		ChainID: f.ctx.ChainID(), AccountNumber: f.app.AccountKeeper.GetAccount(f.ctx, f.sender).GetAccountNumber(),
	}
	sig, err := clienttx.SignWithPrivKey(f.ctx, mode, signer, builder, f.key, f.config, nonce)
	require.NoError(f.t, err)
	require.NoError(f.t, builder.SetSignatures(sig))
	return builder
}

func (f *pepFixture) encode(builder client.TxBuilder) []byte {
	f.t.Helper()
	data, err := f.config.TxEncoder()(builder.GetTx())
	require.NoError(f.t, err)
	return data
}

func (f *pepFixture) execute(general bool, signed []byte) sdk.Events {
	f.t.Helper()
	f.nextHeight++
	identity := strconv.FormatUint(f.nextHeight, 10)
	if general {
		identity = "general-" + identity
	}
	suite := bls.NewBLS12381Suite()
	sk, err := distibe.Extract(suite, f.master, 0, []byte(identity)).SK.MarshalBinary()
	require.NoError(f.t, err)
	var ciphertext bytes.Buffer
	require.NoError(f.t, enc.Encrypt(f.publicKey, []byte(identity), &ciphertext, bytes.NewReader(signed)))
	data := hex.EncodeToString(ciphertext.Bytes())
	prepaid := sdk.NewInt64Coin(replayDenom, replayDeposit)
	require.NoError(f.t, f.app.BankKeeper.SendCoinsFromAccountToModule(f.ctx, f.sender, peptypes.ModuleName, sdk.NewCoins(prepaid)))
	if general {
		f.app.PepKeeper.AppendTxToEntry(f.ctx, identity, peptypes.GeneralEncryptedTx{
			Creator: f.sender.String(), Data: data, ChargedGas: &prepaid,
		})
		f.app.PepKeeper.SetExecutionQueueEntry(f.ctx, peptypes.IdentityExecutionEntry{
			Identity: identity, DecryptionKey: hex.EncodeToString(sk),
		})
	} else {
		f.app.PepKeeper.AppendEncryptedTx(f.ctx, peptypes.EncryptedTx{
			TargetHeight: f.nextHeight, Creator: f.sender.String(), Data: data, ChargedGas: &prepaid,
		})
		f.app.PepKeeper.SetDecryptionKey(f.ctx, peptypes.DecryptionKey{Height: f.nextHeight, Data: hex.EncodeToString(sk)})
		f.app.PepKeeper.SetLatestHeight(f.ctx, identity)
	}
	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	pep := f.app.ModuleManager.Modules[peptypes.ModuleName].(appmodule.HasBeginBlocker)
	require.NoError(f.t, pep.BeginBlock(ctx))
	return ctx.EventManager().Events()
}

func (f *pepFixture) nonce() uint64 {
	nonce, _ := f.app.PepKeeper.GetPepNonce(f.ctx, f.sender.String())
	return nonce.Nonce
}

func (f *pepFixture) balance(addr sdk.AccAddress) int64 {
	return f.app.BankKeeper.GetBalance(f.ctx, addr, replayDenom).Amount.Int64()
}

func (f *pepFixture) normalAnte(raw []byte) error {
	f.t.Helper()
	tx, err := f.config.TxDecoder()(raw)
	require.NoError(f.t, err)
	ctx, _ := f.ctx.CacheContext()
	_, err = f.app.AnteHandler()(ctx.WithTxBytes(raw), tx, false)
	return err
}

func pepOutcome(t *testing.T, events sdk.Events, success bool) string {
	t.Helper()
	for _, event := range events {
		switch event.Type {
		case peptypes.EncryptedTxExecutedEventType:
			require.True(t, success)
			return ""
		case peptypes.EncryptedTxRevertedEventType:
			require.False(t, success)
			for _, attr := range event.Attributes {
				if attr.Key == peptypes.EncryptedTxRevertedEventReason {
					return attr.Value
				}
			}
		}
	}
	t.Fatal("missing PEP execution outcome")
	return ""
}

func TestPEPReplayProtection(t *testing.T) {
	for _, queue := range []struct {
		name    string
		general bool
	}{{"height", false}, {"general", true}} {
		t.Run(queue.name, func(t *testing.T) {
			f := newPEPFixture(t, "0ufair")
			require.EqualValues(t, 1, f.nonce())
			require.Empty(t, f.app.PepKeeper.GetAllPepNonce(f.ctx))

			option := f.option(peptypes.EncryptedTxVersion)
			outer := f.encode(f.sign(&peptypes.MsgSubmitEncryptedTx{
				Creator: f.sender.String(), Data: "00", TargetBlockHeight: 12,
			}, 1))
			require.NoError(t, f.normalAnte(outer))
			normal := f.encode(f.sign(f.bankSend(), 1))
			require.NoError(t, f.normalAnte(normal))
			require.Contains(t, pepOutcome(t, f.execute(queue.general, normal), false), "critical PEP extension")

			inner := f.sign(f.bankSend(), 1, option)
			signedInner := f.encode(inner)
			require.ErrorIs(t, f.normalAnte(signedInner), sdkerrors.ErrUnknownExtensionOptions)

			inner.SetExtensionOptions()
			require.ErrorIs(t, f.normalAnte(f.encode(inner)), sdkerrors.ErrUnauthorized)
			inner.SetNonCriticalExtensionOptions(option)
			require.ErrorIs(t, f.normalAnte(f.encode(inner)), sdkerrors.ErrUnknownExtensionOptions)
			inner.SetNonCriticalExtensionOptions()
			inner.SetExtensionOptions(f.option(2))
			signature, err := inner.GetTx().GetSignaturesV2()
			require.NoError(t, err)
			signData, err := authsigning.GetSignBytesAdapter(f.ctx, f.config.SignModeHandler(),
				signing.SignMode_SIGN_MODE_DIRECT, authsigning.SignerData{
					ChainID: replayChain, AccountNumber: f.app.AccountKeeper.GetAccount(f.ctx, f.sender).GetAccountNumber(),
				}, inner.GetTx())
			require.NoError(t, err)
			require.False(t, f.key.PubKey().VerifySignature(signData, signature[0].Data.(*signing.SingleSignatureData).Signature))

			badSignature := f.sign(f.bankSend(), 1, option)
			signatures, err := badSignature.GetTx().GetSignaturesV2()
			require.NoError(t, err)
			signatures[0].Data.(*signing.SingleSignatureData).Signature[0] ^= 1
			require.NoError(t, badSignature.SetSignatures(signatures...))
			require.Contains(t, pepOutcome(t, f.execute(queue.general, f.encode(badSignature)), false), "invalid inner signature")
			signatures[0].Data.(*signing.SingleSignatureData).SignMode = signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON
			require.NoError(t, badSignature.SetSignatures(signatures...))
			require.Contains(t, pepOutcome(t, f.execute(queue.general, f.encode(badSignature)), false), "SIGN_MODE_DIRECT")

			wrongSigner := banktypes.NewMsgSend(f.receiver, f.sender, sdk.NewCoins(sdk.NewInt64Coin(replayDenom, 1)))
			require.Contains(t, pepOutcome(t, f.execute(queue.general, f.encode(f.sign(wrongSigner, 1, option))), false), "message signer")
			require.Contains(t, pepOutcome(t, f.execute(queue.general, f.encode(f.sign(f.bankSend(), 2, option))), false), "PEP nonce")
			require.Contains(t, pepOutcome(t, f.execute(queue.general, f.encode(f.sign(f.bankSend(), 0, option))), false), "PEP nonce")
			require.Empty(t, f.app.PepKeeper.GetAllPepNonce(f.ctx))
			require.Zero(t, f.balance(f.receiver))

			pepOutcome(t, f.execute(queue.general, signedInner), true)
			require.EqualValues(t, 2, f.nonce())
			require.EqualValues(t, 7, f.balance(f.receiver))
			require.Contains(t, pepOutcome(t, f.execute(queue.general, signedInner), false), "PEP nonce")
			require.EqualValues(t, 2, f.nonce())
			require.EqualValues(t, 7, f.balance(f.receiver))
			require.EqualValues(t, 1, f.app.AccountKeeper.GetAccount(f.ctx, f.sender).GetSequence())
			require.Zero(t, f.app.Mempool().CountTx())
		})
	}
}

func TestPEPRejectsMalformedExtensionsAndNonceOverflow(t *testing.T) {
	f := newPEPFixture(t, "0ufair")
	option := f.option(peptypes.EncryptedTxVersion)
	malformed := f.option(peptypes.EncryptedTxVersion)
	malformed.Value = []byte{0x08, 0x01, 0x08, 0x01}
	for _, tc := range []struct {
		options []*cdctypes.Any
		reason  string
	}{
		{[]*cdctypes.Any{option, option}, "exactly one critical PEP extension"},
		{[]*cdctypes.Any{f.option(2)}, "unsupported PEP extension version"},
		{[]*cdctypes.Any{malformed}, "malformed PEP extension encoding"},
	} {
		raw := f.encode(f.sign(f.bankSend(), 1, tc.options...))
		require.Contains(t, pepOutcome(t, f.execute(false, raw), false), tc.reason)
	}
	jsonTx, err := f.config.TxJSONEncoder()(f.sign(f.bankSend(), 1, option).GetTx())
	require.NoError(t, err)
	duplicate := bytes.Replace(jsonTx, []byte(`"extension_options":`), []byte(`"extensionOptions":[],"extension_options":`), 1)
	require.NotEqual(t, jsonTx, duplicate)
	require.Contains(t, pepOutcome(t, f.execute(false, duplicate), false), "duplicate JSON field")
	require.Empty(t, f.app.PepKeeper.GetAllPepNonce(f.ctx))
	f.app.PepKeeper.SetPepNonce(f.ctx, peptypes.PepNonce{Address: f.sender.String(), Nonce: math.MaxUint64})
	raw := f.encode(f.sign(f.bankSend(), math.MaxUint64, option))
	require.Contains(t, pepOutcome(t, f.execute(false, raw), false), "maximum nonce")
	require.EqualValues(t, uint64(math.MaxUint64), f.nonce())
}

func TestPEPExecutionFailureKeepsNonceAndFees(t *testing.T) {
	for _, outOfGas := range []bool{false, true} {
		t.Run(strconv.FormatBool(outOfGas), func(t *testing.T) {
			f := newPEPFixture(t, "0ufair")
			secondReceiver := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
			one := sdk.NewCoins(sdk.NewInt64Coin(replayDenom, 1))
			msg := &banktypes.MsgMultiSend{
				Inputs: []banktypes.Input{{Address: f.sender.String(), Coins: one.Add(one...)}},
				Outputs: []banktypes.Output{
					{Address: f.receiver.String(), Coins: one},
					{Address: secondReceiver.String(), Coins: one},
				},
			}
			var gasUsed uint64
			f.app.BankKeeper.AppendSendRestriction(func(ctx context.Context, _, to sdk.AccAddress, _ sdk.Coins) (sdk.AccAddress, error) {
				if !to.Equals(secondReceiver) {
					return to, nil
				}
				require.Equal(t, one[0], f.app.BankKeeper.GetBalance(ctx, f.receiver, replayDenom))
				gas := sdk.UnwrapSDKContext(ctx).GasMeter()
				if outOfGas {
					gas.ConsumeGas(gas.Limit(), "force out of gas after first output")
				}
				gasUsed = gas.GasConsumed()
				return nil, errors.New("reject second output")
			})
			initial := f.balance(f.sender)
			raw := f.encode(f.sign(msg, 1, f.option(peptypes.EncryptedTxVersion)))
			reason := pepOutcome(t, f.execute(outOfGas, raw), false)
			if outOfGas {
				require.Contains(t, reason, "out of gas")
				gasUsed = replayGas
			} else {
				require.Contains(t, reason, "reject second output")
			}
			expectedFee := replayFee * int64(gasUsed) / int64(replayGas)
			charged := initial - f.balance(f.sender)
			require.Equal(t, expectedFee, charged)
			require.Equal(t, charged, f.balance(authtypes.NewModuleAddress(peptypes.ModuleName))+
				f.balance(authtypes.NewModuleAddress(authtypes.FeeCollectorName)))
			require.EqualValues(t, 2, f.nonce())
			require.Zero(t, f.balance(f.receiver))
			require.Zero(t, f.balance(secondReceiver))
			require.Contains(t, pepOutcome(t, f.execute(outOfGas, raw), false), "PEP nonce")
			require.EqualValues(t, 2, f.nonce())
		})
	}
}

func TestPEPExecutionUsesConsensusState(t *testing.T) {
	var charged [2]int64
	for i, minGas := range []string{"0ufair", "1000ufair"} {
		f := newPEPFixture(t, minGas)
		checkCtx := f.app.GetContextForCheckTx(nil)
		checkAccount := f.app.AccountKeeper.GetAccount(checkCtx, f.sender)
		require.NotNil(t, checkAccount)
		require.NoError(t, checkAccount.SetSequence(uint64(i+1)))
		f.app.AccountKeeper.SetAccount(checkCtx, checkAccount)
		initial := f.balance(f.sender)
		builder := f.sign(f.bankSend(), 1, f.option(peptypes.EncryptedTxVersion))
		// The CLI emits JSON. Verify that path against real execution.
		jsonTx, err := f.config.TxJSONEncoder()(builder.GetTx())
		require.NoError(t, err)
		pepOutcome(t, f.execute(false, jsonTx), true)
		require.EqualValues(t, 2, f.nonce())
		require.EqualValues(t, 7, f.balance(f.receiver))
		require.EqualValues(t, i+1, f.app.AccountKeeper.GetAccount(checkCtx, f.sender).GetSequence())
		require.Zero(t, f.app.Mempool().CountTx())
		charged[i] = initial - f.balance(f.sender)
	}
	require.Equal(t, charged[0], charged[1])
}

func TestPEPRetainsDepositForZeroExecutionCharge(t *testing.T) {
	for _, fee := range []int64{0, 1} {
		t.Run(strconv.FormatInt(fee, 10), func(t *testing.T) {
			f := newPEPFixture(t, "0ufair")
			f.fee = fee
			initial := f.balance(f.sender)
			signed := f.encode(f.sign(f.bankSend(), 1, f.option(peptypes.EncryptedTxVersion)))
			pepOutcome(t, f.execute(false, signed), true)
			require.EqualValues(t, replayDeposit+7, initial-f.balance(f.sender))
			require.EqualValues(t, replayDeposit, f.balance(authtypes.NewModuleAddress(peptypes.ModuleName)))
			require.Zero(t, f.balance(authtypes.NewModuleAddress(authtypes.FeeCollectorName)))
			require.EqualValues(t, 2, f.nonce())
		})
	}
}

func TestPEPPreMeterRejectionRetainsOnlyDeposit(t *testing.T) {
	f := newPEPFixture(t, "0ufair")
	initial := f.balance(f.sender)
	require.Contains(t, pepOutcome(t, f.execute(false, []byte("{}")), false), "missing TxBody")
	require.EqualValues(t, replayDeposit, initial-f.balance(f.sender))
	require.EqualValues(t, replayDeposit, f.balance(authtypes.NewModuleAddress(peptypes.ModuleName)))
	require.Zero(t, f.balance(authtypes.NewModuleAddress(authtypes.FeeCollectorName)))
	require.EqualValues(t, 1, f.nonce())
}
