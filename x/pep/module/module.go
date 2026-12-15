package pep

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"cosmossdk.io/core/appmodule"
	commontypes "github.com/Fairblock/fairyring/x/common/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/telemetry"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	porttypes "github.com/cosmos/ibc-go/v8/modules/core/05-port/types"
	bls "github.com/drand/kyber-bls12381"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/spf13/cobra"

	// this line is used by starport scaffolding # 1

	"github.com/Fairblock/fairyring/x/pep/client/cli"
	"github.com/Fairblock/fairyring/x/pep/keeper"
	"github.com/Fairblock/fairyring/x/pep/types"
)

var (
	_ module.AppModuleBasic      = (*AppModule)(nil)
	_ module.HasGenesis          = (*AppModule)(nil)
	_ module.HasInvariants       = (*AppModule)(nil)
	_ module.HasConsensusVersion = (*AppModule)(nil)

	_ appmodule.AppModule       = (*AppModule)(nil)
	_ appmodule.HasBeginBlocker = (*AppModule)(nil)
	_ appmodule.HasEndBlocker   = (*AppModule)(nil)
	_ porttypes.IBCModule       = IBCModule{}
)

// ConsensusVersion defines the current x/pep module consensus version.
const ConsensusVersion = 4

// ----------------------------------------------------------------------------
// AppModuleBasic
// ----------------------------------------------------------------------------

// AppModuleBasic implements the AppModuleBasic interface that defines the
// independent methods a Cosmos SDK module needs to implement.
type AppModuleBasic struct {
	cdc codec.BinaryCodec
}

func NewAppModuleBasic(cdc codec.BinaryCodec) AppModuleBasic {
	return AppModuleBasic{cdc: cdc}
}

// Name returns the name of the module as a string.
func (AppModuleBasic) Name() string {
	return types.ModuleName
}

// RegisterLegacyAminoCodec registers the amino codec for the module, which is used
// to marshal and unmarshal structs to/from []byte in order to persist them in the module's KVStore.
func (AppModuleBasic) RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {}

// RegisterInterfaces registers a module's interface types and their concrete implementations as proto.Message.
func (a AppModuleBasic) RegisterInterfaces(reg cdctypes.InterfaceRegistry) {
	types.RegisterInterfaces(reg)
}

// DefaultGenesis returns a default GenesisState for the module, marshalled to json.RawMessage.
// The default GenesisState need to be defined by the module developer and is primarily used for testing.
func (AppModuleBasic) DefaultGenesis(cdc codec.JSONCodec) json.RawMessage {
	return cdc.MustMarshalJSON(types.DefaultGenesis())
}

// ValidateGenesis used to validate the GenesisState, given in its json.RawMessage form.
func (AppModuleBasic) ValidateGenesis(cdc codec.JSONCodec, config client.TxEncodingConfig, bz json.RawMessage) error {
	var genState types.GenesisState
	if err := cdc.UnmarshalJSON(bz, &genState); err != nil {
		return fmt.Errorf("failed to unmarshal %s genesis state: %w", types.ModuleName, err)
	}
	return genState.Validate()
}

// RegisterGRPCGatewayRoutes registers the gRPC Gateway routes for the module.
func (AppModuleBasic) RegisterGRPCGatewayRoutes(clientCtx client.Context, mux *runtime.ServeMux) {
	if err := types.RegisterQueryHandlerClient(context.Background(), mux, types.NewQueryClient(clientCtx)); err != nil {
		panic(err)
	}
}

// GetTxCmd returns the root Tx command for the module.
// These commands enrich the AutoCLI tx commands.
func (a AppModuleBasic) GetTxCmd() *cobra.Command {
	return cli.GetTxCmd()
}

// ----------------------------------------------------------------------------
// AppModule
// ----------------------------------------------------------------------------

// AppModule implements the AppModule interface that defines the inter-dependent methods that modules need to implement
type AppModule struct {
	AppModuleBasic

	keeper        keeper.Keeper
	accountKeeper ante.AccountKeeper
	bankKeeper    types.BankKeeper

	msgServiceRouter *baseapp.MsgServiceRouter
	txConfig         client.TxConfig
	validateInnerTx  sdk.AnteHandler
	codec            codec.Codec
}

func NewAppModule(
	cdc codec.Codec,
	keeper keeper.Keeper,
	accountKeeper ante.AccountKeeper,
	bankKeeper types.BankKeeper,
	msgServiceRouter *baseapp.MsgServiceRouter,
	txConfig client.TxConfig,
	validateInnerTx sdk.AnteHandler,
) AppModule {
	return AppModule{
		AppModuleBasic:   NewAppModuleBasic(cdc),
		keeper:           keeper,
		accountKeeper:    accountKeeper,
		bankKeeper:       bankKeeper,
		msgServiceRouter: msgServiceRouter,
		txConfig:         txConfig,
		validateInnerTx:  validateInnerTx,
		codec:            cdc,
	}
}

// RegisterServices registers a gRPC query service to respond to the module-specific gRPC queries
func (am AppModule) RegisterServices(cfg module.Configurator) {
	types.RegisterMsgServer(cfg.MsgServer(), keeper.NewMsgServerImpl(am.keeper))
	types.RegisterQueryServer(cfg.QueryServer(), am.keeper)
	m := keeper.NewMigrator(am.keeper)
	if err := cfg.RegisterMigration(types.ModuleName, 1, m.Migrate1to2); err != nil {
		panic(fmt.Errorf("failed to migrate x/%s from version 1 to 2: %w", types.ModuleName, err))
	}
	if err := cfg.RegisterMigration(types.ModuleName, 2, m.Migrate2to3); err != nil {
		panic(fmt.Errorf("failed to migrate x/%s from version 2 to 3: %w", types.ModuleName, err))
	}
	// Version 4 changes execution rules and uses the existing nonce and queue stores.
	if err := cfg.RegisterMigration(types.ModuleName, 3, func(sdk.Context) error { return nil }); err != nil {
		panic(fmt.Errorf("failed to migrate x/%s from version 3 to 4: %w", types.ModuleName, err))
	}
}

// RegisterInvariants registers the invariants of the module. If an invariant deviates from its predicted value, the InvariantRegistry triggers appropriate logic (most often the chain will be halted)
func (am AppModule) RegisterInvariants(_ sdk.InvariantRegistry) {}

// InitGenesis performs the module's genesis initialization. It returns no validator updates.
func (am AppModule) InitGenesis(ctx sdk.Context, cdc codec.JSONCodec, gs json.RawMessage) {
	var genState types.GenesisState
	// Initialize global index to index in genesis state
	cdc.MustUnmarshalJSON(gs, &genState)

	InitGenesis(ctx, am.keeper, genState)
}

// ExportGenesis returns the module's exported genesis state as raw JSON bytes.
func (am AppModule) ExportGenesis(ctx sdk.Context, cdc codec.JSONCodec) json.RawMessage {
	genState := ExportGenesis(ctx, am.keeper)
	return cdc.MustMarshalJSON(genState)
}

// ConsensusVersion is a sequence number for state-breaking change of the module.
// It should be incremented on each consensus-breaking change introduced by the module.
// To avoid wrong/empty versions, the initial version should be set to 1.
func (AppModule) ConsensusVersion() uint64 { return ConsensusVersion }

// BeginBlock contains the logic that is automatically triggered at the beginning of each block.
// The begin block implementation is optional.
func (am AppModule) BeginBlock(cctx context.Context) error {
	ctx := sdk.UnwrapSDKContext(cctx)
	strLastExecutedHeight := am.keeper.GetLastExecutedHeight(ctx)
	lastExecutedHeight, err := strconv.ParseUint(strLastExecutedHeight, 10, 64)

	if err != nil {
		am.keeper.Logger().Error("Last executed height not exists")
		lastExecutedHeight = 0
	}

	strHeight := am.keeper.GetLatestHeight(ctx)
	height, err := strconv.ParseUint(strHeight, 10, 64)

	if err != nil {
		am.keeper.Logger().Error("Latest height does not exists")
		height = 0
	}

	am.keeper.Logger().Info(fmt.Sprintf("Last executed Height: %d", lastExecutedHeight))
	am.keeper.Logger().Info(fmt.Sprintf("Latest height from fairyring: %s", strHeight))

	activePubkey, found := am.keeper.GetActivePubkey(ctx)
	if !found {
		am.keeper.Logger().Error("Active public key does not exists")
		return nil
	}

	if len(activePubkey.Creator) == 0 && len(activePubkey.PublicKey) == 0 {
		am.keeper.Logger().Error("Active public key does not exists")
		return nil
	}

	suite := bls.NewBLS12381Suite()

	publicKeyPoint, err := am.keeper.GetPubkeyPoint(activePubkey.PublicKey, suite)
	if err != nil {
		am.keeper.Logger().Error("Unabe to get Pubkey Point with suite")
		return nil
	}

	// loop over all encrypted Txs from the last executed height to the current height
	for h := lastExecutedHeight + 1; h <= height; h++ {
		arr := am.keeper.GetEncryptedTxAllFromHeight(ctx, h)
		am.keeper.SetLastExecutedHeight(ctx, strconv.FormatUint(h, 10))

		key, found := am.keeper.GetDecryptionKey(ctx, h)
		if !found {
			am.keeper.Logger().Error(fmt.Sprintf("Decryption key not found for block height: %d, Removing all the encrypted txs...", h))
			encryptedTxs := am.keeper.GetEncryptedTxAllFromHeight(ctx, h)
			if len(encryptedTxs.EncryptedTxs) > 0 {
				am.keeper.SetAllEncryptedTxExpired(ctx, h)
				am.keeper.Logger().Info(fmt.Sprintf("Updated total %d encrypted txs at block %d to expired", len(encryptedTxs.EncryptedTxs), h))
				indexes := make([]string, 0)
				for _, v := range encryptedTxs.EncryptedTxs {
					indexes = append(indexes, strconv.FormatUint(v.Index, 10))
				}
				ctx.EventManager().EmitEvent(
					sdk.NewEvent(types.EncryptedTxDiscardedEventType,
						sdk.NewAttribute(types.EncryptedTxDiscardedEventTxIDs, strings.Join(indexes, ",")),
						sdk.NewAttribute(types.EncryptedTxDiscardedEventHeight, strconv.FormatUint(h, 10)),
					),
				)
			} else {
				am.keeper.Logger().Info(fmt.Sprintf("No encrypted tx found at block %d", h))
			}
			continue
		}

		// execute registered contracts
		contracts, found := am.keeper.GetContractEntriesByID(ctx, strconv.FormatUint(h, 10))
		if found && len(contracts.Contracts) != 0 {
			for _, contract := range contracts.Contracts {
				am.keeper.ExecuteContract(
					ctx,
					contract.ContractAddress,
					types.ExecuteContractMsg{
						Identity:      strconv.FormatUint(h, 10),
						Pubkey:        activePubkey.PublicKey,
						DecryptionKey: key.Data,
					},
				)
			}
		}

		skPoint, err := am.keeper.GetSKPoint(key.Data, suite)
		if err != nil {
			continue
		}

		for _, eachTx := range arr.EncryptedTxs {
			am.keeper.SetEncryptedTxProcessedHeight(ctx, eachTx.TargetHeight, eachTx.Index, uint64(ctx.BlockHeight())) // #nosec G115
			tx := convertEncTxToDecryptionTx(eachTx)
			err := am.decryptAndExecuteTx(ctx, tx, publicKeyPoint, skPoint)
			if err != nil {
				continue
			}
			telemetry.IncrCounter(1, types.KeyTotalSuccessEncryptedTx)
		}
	}

	// loop over all entries in the general enc tx queue
	entries := am.keeper.GetAllGenEncTxExecutionQueueEntry(ctx)
	for _, entry := range entries {
		if entry.DecryptionKey == "" {
			am.keeper.Logger().Error("decryption key not found in entry with req-id: ", entry.Identity)
			am.keeper.RemoveExecutionQueueEntry(ctx, entry.Identity)
			continue
		}

		// execute registered contracts
		contracts, found := am.keeper.GetContractEntriesByID(ctx, entry.Identity)
		if found && len(contracts.Contracts) != 0 {
			for _, contract := range contracts.Contracts {
				am.keeper.ExecuteContract(
					ctx,
					contract.ContractAddress,
					types.ExecuteContractMsg{
						Identity:      entry.Identity,
						Pubkey:        entry.Pubkey,
						DecryptionKey: entry.DecryptionKey,
					},
				)
			}
		}

		if found {
			am.keeper.RemoveContractEntry(ctx, entry.Identity)
		}

		if entry.TxList == nil {
			am.keeper.Logger().Info("No encrypted txs found for entry with req-id: ", entry.Identity)
			am.keeper.RemoveExecutionQueueEntry(ctx, entry.Identity)
			continue
		}

		skPoint, err := am.keeper.GetSKPoint(entry.DecryptionKey, suite)
		if err != nil {
			continue
		}

		// loop over all txs in the entry
		for _, eachTx := range entry.TxList.EncryptedTxs {
			tx := convertGenEncTxToDecryptionTx(eachTx)
			err := am.decryptAndExecuteTx(ctx, tx, publicKeyPoint, skPoint)
			if err != nil {
				continue
			}

			telemetry.IncrCounter(1, types.KeyTotalSuccessEncryptedTx)
		}

		am.keeper.Logger().Info("executed txs for entry with req-id: ", entry.Identity)
		am.keeper.RemoveExecutionQueueEntry(ctx, entry.Identity)
	}
	return nil
}

// EndBlock contains the logic that is automatically triggered at the end of each block.
// The end block implementation is optional.
func (am AppModule) EndBlock(cctx context.Context) error {
	ctx := sdk.UnwrapSDKContext(cctx)
	params := am.keeper.GetParams(ctx)
	if !params.IsSourceChain {
		err := am.keeper.QueryFairyringCurrentKeys(ctx)
		if err != nil {
			am.keeper.Logger().Error("Endblocker get keys err", err)
			am.keeper.Logger().Error(err.Error())
		}
	}
	strHeight := am.keeper.GetLatestHeight(ctx)
	height, err := strconv.ParseUint(strHeight, 10, 64)
	if err != nil {
		am.keeper.Logger().Error("Latest height does not exists in EndBlock")
		return nil
	}

	ak, found := am.keeper.GetActivePubkey(ctx)
	if found {
		if ak.Expiry <= height {
			am.keeper.DeleteActivePubkey(ctx)
		} else {
			return nil
		}
	}

	qk, found := am.keeper.GetQueuedPubkey(ctx)
	if found {
		if qk.Expiry > height {
			newActiveKey := commontypes.ActivePublicKey(qk)

			am.keeper.SetActivePubkey(ctx, newActiveKey)
		}
		am.keeper.DeleteQueuedPubkey(ctx)
	}
	return nil
}

// IsOnePerModuleType implements the depinject.OnePerModuleType interface.
func (am AppModule) IsOnePerModuleType() {}

// IsAppModule implements the appmodule.AppModule interface.
func (am AppModule) IsAppModule() {}

// ----------------------------------------------------------------------------
// App Wiring Setup
// ----------------------------------------------------------------------------
//
//func init() {
//	appmodule.Register(
//		&modulev1.Module{},
//		appmodule.Provide(ProvideModule),
//	)
//}
//
//type ModuleInputs struct {
//	depinject.In
//
//	StoreService store.KVStoreService
//	Cdc          codec.Codec
//	Config       *modulev1.Module
//	Logger       log.Logger
//
//	AccountKeeper types.AccountKeeper
//	BankKeeper    types.BankKeeper
//
//	IBCKeeperFn        func() *ibckeeper.Keeper                   `optional:"true"`
//	CapabilityScopedFn func(string) capabilitykeeper.ScopedKeeper `optional:"true"`
//
//	MsgServiceRouter *baseapp.MsgServiceRouter
//	TxConfig         client.TxConfig
//	// imCheck         func(txEncoder sdk.TxEncoder, tx sdk.Tx) (sdk.GasInfo, *sdk.Result, error)
//}
//
//type ModuleOutputs struct {
//	depinject.Out
//
//	PepKeeper keeper.Keeper
//	Module    appmodule.AppModule
//}
//
//func ProvideModule(in ModuleInputs) ModuleOutputs {
//	// default to governance authority if not provided
//	authority := authtypes.NewModuleAddress(govtypes.ModuleName)
//	if in.Config.Authority != "" {
//		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
//	}
//	k := keeper.NewKeeper(
//		in.Cdc,
//		in.StoreService,
//		in.Logger,
//		authority.String(),
//		in.IBCKeeperFn,
//		in.CapabilityScopedFn,
//		in.AccountKeeper,
//		in.BankKeeper,
//	)
//	m := NewAppModule(
//		in.Cdc,
//		k,
//		in.AccountKeeper,
//		in.BankKeeper,
//		in.MsgServiceRouter,
//		in.TxConfig,
//	)
//
//	return ModuleOutputs{PepKeeper: k, Module: m}
//}

// --------------------------------------------------------------
//	Functions for decrypting, parsing and handling encrypted tx
// --------------------------------------------------------------

type DecryptionTx struct {
	Identity               string
	Index                  uint64
	Data                   string
	Creator                string
	ChargedGas             *sdk.Coin
	ProcessedAtChainHeight uint64
	Expired                bool
}

func convertEncTxToDecryptionTx(tx types.EncryptedTx) DecryptionTx {
	dtx := DecryptionTx{
		Identity:               strconv.FormatUint(tx.TargetHeight, 10),
		Index:                  tx.Index,
		Data:                   tx.Data,
		Creator:                tx.Creator,
		ChargedGas:             tx.ChargedGas,
		ProcessedAtChainHeight: tx.ProcessedAtChainHeight,
		Expired:                tx.Expired,
	}
	return dtx
}

func convertGenEncTxToDecryptionTx(tx types.GeneralEncryptedTx) DecryptionTx {
	dtx := DecryptionTx{
		Identity:   tx.Identity,
		Index:      tx.Index,
		Data:       tx.Data,
		Creator:    tx.Creator,
		ChargedGas: tx.ChargedGas,
	}
	return dtx
}

type UnderlyingTxEvent struct {
	Type       string           `json:"type"`
	Attributes []EventAttribute `json:"attributes"`
}

type EventAttribute struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Index bool   `json:"index"`
}
