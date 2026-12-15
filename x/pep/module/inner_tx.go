package pep

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"

	cosmosmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	txsigning "cosmossdk.io/x/tx/signing"
	enc "github.com/FairBlock/DistributedIBE/encryption"
	"github.com/Fairblock/fairyring/x/pep/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/telemetry"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/drand/kyber"
	"google.golang.org/protobuf/types/known/anypb"
)

func (am AppModule) decryptAndExecuteTx(
	ctx sdk.Context, queued DecryptionTx, publicKey, decryptionKey kyber.Point,
) (err error) {
	var creator sdk.AccAddress
	var meter storetypes.GasMeter
	var prepaid sdk.Coin
	var gasCap cosmosmath.Int
	started := false
	defer func() {
		if recovered := recover(); recovered != nil {
			err = executionPanic(ctx, recovered)
		}
		if err == nil {
			return
		}
		if !started && meter != nil && creator != nil && prepaid.IsValid() && prepaid.IsPositive() {
			// Before the meter exists the deposit covers decryption and decoding.
			// Afterward, rejected inputs can spend their submission deposit only.
			gasUsed := meter.GasConsumedToLimit()
			refund := prepaid.Amount.Sub(cosmosmath.MinInt(prepaid.Amount, cosmosmath.NewIntFromUint64(gasUsed)))
			feeCtx, writeFees := ctx.CacheContext()
			if refundErr := am.refundFee(feeCtx, types.ModuleName, creator, prepaid.Denom, refund); refundErr != nil {
				ctx.Logger().Error("refund for rejected encrypted transaction failed", "error", refundErr)
			} else {
				writeFees()
			}
		}
		ctx.Logger().Error("encrypted transaction failed", "error", err)
		ctx.EventManager().EmitEvent(sdk.NewEvent(types.EncryptedTxRevertedEventType,
			sdk.NewAttribute(types.EncryptedTxRevertedEventCreator, queued.Creator),
			sdk.NewAttribute(types.EncryptedTxRevertedEventIdentity, queued.Identity),
			sdk.NewAttribute(types.EncryptedTxRevertedEventReason, err.Error()),
			sdk.NewAttribute(types.EncryptedTxRevertedEventIndex, strconv.FormatUint(queued.Index, 10)),
		))
		telemetry.IncrCounter(1, types.KeyTotalFailedEncryptedTx)
	}()

	creator, err = sdk.AccAddressFromBech32(queued.Creator)
	if err != nil {
		return fmt.Errorf("invalid encrypted transaction creator: %w", err)
	}
	if queued.ChargedGas == nil {
		configured := am.keeper.MinGasPrice(ctx)
		prepaid = sdk.NewInt64Coin(configured.Denom, 0)
		gasCap = configured.Amount
	} else {
		prepaid = *queued.ChargedGas
		gasCap = prepaid.Amount
	}
	if !prepaid.IsValid() {
		return fmt.Errorf("invalid encrypted transaction deposit")
	}

	ciphertext, err := hex.DecodeString(queued.Data)
	if err != nil {
		return fmt.Errorf("decode encrypted transaction: %w", err)
	}
	var plaintext bytes.Buffer
	if err := enc.Decrypt(publicKey, decryptionKey, &plaintext, bytes.NewReader(ciphertext)); err != nil {
		return fmt.Errorf("decrypt encrypted transaction: %w", err)
	}

	txBytes := plaintext.Bytes()
	decoded, err := am.txConfig.TxDecoder()(txBytes)
	jsonTx := err != nil
	if jsonTx {
		// The SDK's JSON decoder can collapse repeated object keys before validation.
		decoder := json.NewDecoder(bytes.NewReader(txBytes))
		decoder.UseNumber()
		if err := checkInnerJSON(decoder); err != nil {
			return fmt.Errorf("decode inner transaction: %w", err)
		}
		if _, err := decoder.Token(); err != io.EOF {
			return fmt.Errorf("unexpected data after inner transaction JSON")
		}
		decoded, err = am.txConfig.TxJSONDecoder()(txBytes)
		if err != nil {
			return fmt.Errorf("decode inner transaction: %w", err)
		}
	}
	tx, ok := decoded.(authsigning.Tx)
	if !ok {
		return fmt.Errorf("inner transaction cannot be authenticated")
	}
	if err := tx.ValidateBasic(); err != nil {
		return err
	}
	if jsonTx {
		txBytes, err = am.txConfig.TxEncoder()(tx)
		if err != nil {
			return fmt.Errorf("encode inner transaction: %w", err)
		}
	}

	gasLimit := tx.GetGas()
	if gasLimit == 0 {
		return fmt.Errorf("inner transaction requires a positive gas limit")
	}
	// Keep the submission-time PEP gas cap when a deposit was collected.
	executionLimit := gasLimit
	if !gasCap.IsNil() && gasCap.IsPositive() && gasCap.IsUint64() {
		executionLimit = min(executionLimit, gasCap.Uint64())
	}
	consensusParams := ctx.ConsensusParams()
	if maxGas := consensusParams.GetBlock().GetMaxGas(); maxGas > 0 {
		executionLimit = min(executionLimit, uint64(maxGas))
	}
	meter = storetypes.NewGasMeter(executionLimit)
	attemptCtx, writeAttempt := ctx.CacheContext()
	innerCtx := attemptCtx.WithGasMeter(meter).WithTxBytes(txBytes)
	innerCtx, err = am.validateInnerTx(innerCtx, tx, false)
	if err != nil {
		return err
	}

	msg, account, nonce, err := am.authenticateInnerTx(innerCtx, tx, creator)
	if err != nil {
		return err
	}
	handler := am.msgServiceRouter.Handler(msg)
	if handler == nil {
		return sdkerrors.ErrUnknownRequest.Wrapf("no PEP handler for %s", sdk.MsgTypeURL(msg))
	}

	fees := tx.GetFee()
	if err := fees.Validate(); err != nil {
		return err
	}
	var fee sdk.Coin
	reserved := cosmosmath.ZeroInt()
	if len(fees) != 0 {
		if len(fees) != 1 || fees[0].Denom != prepaid.Denom {
			return fmt.Errorf("inner transaction fee must use the PEP deposit denomination %s", prepaid.Denom)
		}
		fee = fees[0]
		maxCharge := gasCharge(fee.Amount, executionLimit, gasLimit)
		reserved = cosmosmath.MaxInt(maxCharge.Sub(prepaid.Amount), cosmosmath.ZeroInt())
		if reserved.IsPositive() {
			if err := ante.DeductFees(am.bankKeeper, attemptCtx, account, sdk.NewCoins(sdk.NewCoin(fee.Denom, reserved))); err != nil {
				return fmt.Errorf("reserve inner transaction fee: %w", err)
			}
		}
	}

	am.keeper.SetPepNonce(attemptCtx, types.PepNonce{Address: creator.String(), Nonce: nonce + 1})
	started = true
	defer writeAttempt()
	msgCtx, writeMsg := innerCtx.CacheContext()
	result, msgErr := runInnerMessage(msgCtx, handler, msg)

	// Refund against the same charge on success and failure. A failed message
	// discards its writes and events while retaining the nonce and fee charge.
	settleCtx := attemptCtx
	if msgErr == nil {
		settleCtx = msgCtx.WithGasMeter(ctx.GasMeter())
	}
	if len(fees) != 0 {
		charge := gasCharge(fee.Amount, meter.GasConsumedToLimit(), gasLimit)
		feeCtx, writeFees := settleCtx.CacheContext()
		refundErr := am.settleInnerFee(feeCtx, creator, prepaid, charge, reserved)
		if refundErr == nil {
			writeFees()
		} else {
			// The fee remains reserved and the message cache is discarded.
			return fmt.Errorf("settle inner transaction fee: %w", refundErr)
		}
	}

	if msgErr != nil {
		return msgErr
	}
	am.emitInnerSuccess(msgCtx, queued, tx.GetMemo(), result)
	writeMsg()
	return nil
}

// checkInnerJSON rejects repeated fields before JSON is converted to a signed TxBody.
func checkInnerJSON(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		if token == json.Delim('{') {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			switch name {
			case "extensionOptions":
				name = "extension_options"
			case "nonCriticalExtensionOptions":
				name = "non_critical_extension_options"
			}
			if _, exists := seen[name]; exists {
				return fmt.Errorf("duplicate JSON field %q", name)
			}
			seen[name] = struct{}{}
		}
		if err := checkInnerJSON(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func (am AppModule) authenticateInnerTx(ctx sdk.Context, tx authsigning.Tx, creator sdk.AccAddress) (sdk.Msg, sdk.AccountI, uint64, error) {
	if err := validateEncryptedExtension(tx); err != nil {
		return nil, nil, 0, err
	}
	msgs := tx.GetMsgs()
	if len(msgs) != 1 || msgs[0] == nil {
		return nil, nil, 0, fmt.Errorf("inner transaction requires exactly one message")
	}
	msg := msgs[0]
	signers, _, err := am.codec.GetMsgV1Signers(msg)
	if err != nil {
		return nil, nil, 0, err
	}
	if len(signers) != 1 || !bytes.Equal(signers[0], creator) ||
		!bytes.Equal(tx.FeePayer(), creator) || len(tx.FeeGranter()) != 0 {
		return nil, nil, 0, sdkerrors.ErrUnauthorized.Wrap("inner message signer and fee payer must be the encrypted transaction creator, with no fee granter")
	}
	if basic, ok := msg.(sdk.HasValidateBasic); ok {
		if err := basic.ValidateBasic(); err != nil {
			return nil, nil, 0, err
		}
	}

	account := am.accountKeeper.GetAccount(ctx, creator)
	if account == nil {
		return nil, nil, 0, sdkerrors.ErrUnknownAddress.Wrap("encrypted transaction creator account does not exist")
	}
	sigs, err := tx.GetSignaturesV2()
	if err != nil {
		return nil, nil, 0, err
	}
	if len(sigs) != 1 || sigs[0].PubKey == nil {
		return nil, nil, 0, fmt.Errorf("inner transaction requires one signature with its public key")
	}
	sig := sigs[0]
	data, ok := sig.Data.(*signing.SingleSignatureData)
	if !ok || data == nil || data.SignMode != signing.SignMode_SIGN_MODE_DIRECT || len(data.Signature) == 0 {
		return nil, nil, 0, fmt.Errorf("inner transaction requires a nonempty SIGN_MODE_DIRECT signature")
	}
	if !bytes.Equal(sig.PubKey.Address(), creator) ||
		(account.GetPubKey() != nil && !account.GetPubKey().Equals(sig.PubKey)) {
		return nil, nil, 0, sdkerrors.ErrUnauthorized.Wrap("inner signature public key does not match the creator")
	}

	nonce, _ := am.keeper.GetPepNonce(ctx, creator.String())
	if nonce.Nonce == math.MaxUint64 {
		return nil, nil, 0, sdkerrors.ErrWrongSequence.Wrap("maximum nonce cannot be consumed")
	}
	if sig.Sequence != nonce.Nonce {
		return nil, nil, 0, sdkerrors.ErrWrongSequence.Wrapf("PEP nonce: got %d, expected %d", sig.Sequence, nonce.Nonce)
	}
	verifiable, ok := tx.(authsigning.V2AdaptableTx)
	if !ok {
		return nil, nil, 0, fmt.Errorf("inner transaction does not support direct signature verification")
	}
	packedKey, err := cdctypes.NewAnyWithValue(sig.PubKey)
	if err != nil {
		return nil, nil, 0, err
	}
	if err := ante.DefaultSigVerificationGasConsumer(ctx.GasMeter(), sig, am.accountKeeper.GetParams(ctx)); err != nil {
		return nil, nil, 0, err
	}
	signer := txsigning.SignerData{
		Address:       creator.String(),
		ChainID:       ctx.ChainID(),
		AccountNumber: account.GetAccountNumber(),
		Sequence:      nonce.Nonce,
		PubKey:        &anypb.Any{TypeUrl: packedKey.TypeUrl, Value: packedKey.Value},
	}
	if err := authsigning.VerifySignature(ctx, sig.PubKey, signer, data, am.txConfig.SignModeHandler(), verifiable.GetSigningTxData()); err != nil {
		return nil, nil, 0, sdkerrors.ErrUnauthorized.Wrapf("invalid inner signature: %s", err)
	}
	return msg, account, nonce.Nonce, nil
}

func validateEncryptedExtension(tx sdk.Tx) error {
	options, ok := tx.(ante.HasExtensionOptionsTx)
	if !ok {
		return sdkerrors.ErrUnknownExtensionOptions.Wrap("missing PEP extension")
	}
	critical := options.GetExtensionOptions()
	if len(critical) != 1 || len(options.GetNonCriticalExtensionOptions()) != 0 ||
		critical[0] == nil || critical[0].TypeUrl != types.EncryptedTxExtensionURL {
		return sdkerrors.ErrUnknownExtensionOptions.Wrap("inner transaction requires exactly one critical PEP extension")
	}
	option, ok := critical[0].GetCachedValue().(*types.ExtensionOptionEncryptedTx)
	if !ok || option == nil {
		return sdkerrors.ErrUnknownExtensionOptions.Wrap("malformed PEP extension")
	}
	if option.Version != types.EncryptedTxVersion {
		return sdkerrors.ErrUnknownExtensionOptions.Wrapf("unsupported PEP extension version %d", option.Version)
	}
	canonical, err := option.Marshal()
	if err != nil || !bytes.Equal(critical[0].Value, canonical) {
		return sdkerrors.ErrUnknownExtensionOptions.Wrap("malformed PEP extension encoding")
	}
	return nil
}

func gasCharge(fee cosmosmath.Int, used, limit uint64) cosmosmath.Int {
	// The result is bounded by fee. Use big.Int for the intermediate product.
	amount := fee.BigInt()
	amount.Mul(amount, new(big.Int).SetUint64(used))
	amount.Quo(amount, new(big.Int).SetUint64(limit))
	return cosmosmath.NewIntFromBigInt(amount)
}

func (am AppModule) settleInnerFee(ctx sdk.Context, creator sdk.AccAddress, prepaid sdk.Coin, charge, reserved cosmosmath.Int) error {
	// A zero execution charge keeps the same deposit as a fee-free inner transaction.
	if charge.IsZero() {
		return am.refundFee(ctx, authtypes.FeeCollectorName, creator, prepaid.Denom, reserved)
	}
	depositUsed := cosmosmath.MinInt(charge, prepaid.Amount)
	if err := am.refundFee(ctx, types.ModuleName, creator, prepaid.Denom, prepaid.Amount.Sub(depositUsed)); err != nil {
		return err
	}
	return am.refundFee(ctx, authtypes.FeeCollectorName, creator, prepaid.Denom, reserved.Sub(charge.Sub(depositUsed)))
}

func (am AppModule) refundFee(ctx sdk.Context, module string, creator sdk.AccAddress, denom string, amount cosmosmath.Int) error {
	if amount.IsZero() {
		return nil
	}
	return am.bankKeeper.SendCoinsFromModuleToAccount(ctx, module, creator, sdk.NewCoins(sdk.NewCoin(denom, amount)))
}

func runInnerMessage(ctx sdk.Context, handler baseapp.MsgServiceHandler, msg sdk.Msg) (result *sdk.Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = executionPanic(ctx, recovered)
		}
	}()
	result, err = handler(ctx, msg)
	if err == nil && result == nil {
		return nil, fmt.Errorf("inner message handler returned no result")
	}
	return result, err
}

func executionPanic(ctx sdk.Context, recovered any) error {
	switch recovered.(type) {
	case storetypes.ErrorOutOfGas, storetypes.ErrorGasOverflow:
		return sdkerrors.ErrOutOfGas.Wrap("PEP inner transaction")
	default:
		ctx.Logger().Error("panic in PEP inner transaction", "panic", recovered)
		return sdkerrors.ErrPanic.Wrap("PEP inner transaction")
	}
}

func (am AppModule) emitInnerSuccess(ctx sdk.Context, queued DecryptionTx, memo string, result *sdk.Result) {
	events := make([]UnderlyingTxEvent, 0, len(result.Events))
	for _, event := range result.Events {
		attributes := make([]EventAttribute, 0, len(event.Attributes))
		for _, attr := range event.Attributes {
			attributes = append(attributes, EventAttribute{Key: attr.Key, Value: attr.Value, Index: attr.Index})
		}
		events = append(events, UnderlyingTxEvent{Type: event.Type, Attributes: attributes})
	}
	encodedEvents, _ := json.Marshal(events)
	ctx.EventManager().EmitEvent(sdk.NewEvent(types.EncryptedTxExecutedEventType,
		sdk.NewAttribute(types.EncryptedTxExecutedEventCreator, queued.Creator),
		sdk.NewAttribute(types.EncryptedTxExecutedEventIdentity, queued.Identity),
		sdk.NewAttribute(types.EncryptedTxExecutedEventData, queued.Data),
		sdk.NewAttribute(types.EncryptedTxExecutedEventIndex, strconv.FormatUint(queued.Index, 10)),
		sdk.NewAttribute(types.EncryptedTxExecutedEventMemo, memo),
		sdk.NewAttribute(types.EncryptedTxExecutedEventUnderlyingEvents, string(encodedEvents)),
	))
}
