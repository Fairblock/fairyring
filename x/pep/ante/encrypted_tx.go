package ante

import (
	peptypes "github.com/Fairblock/fairyring/x/pep/types"
	"github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	sdkante "github.com/cosmos/cosmos-sdk/x/auth/ante"
)

// RejectEncryptedTxDecorator keeps PEP inner transactions out of the normal transaction path.
type RejectEncryptedTxDecorator struct{}

func (RejectEncryptedTxDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if options, ok := tx.(sdkante.HasExtensionOptionsTx); ok {
		for _, group := range [][]*types.Any{options.GetExtensionOptions(), options.GetNonCriticalExtensionOptions()} {
			for _, option := range group {
				if option != nil && option.TypeUrl == peptypes.EncryptedTxExtensionURL {
					return ctx, sdkerrors.ErrUnknownExtensionOptions.Wrap("PEP inner transactions must execute through PEP")
				}
			}
		}
	}
	return next(ctx, tx, simulate)
}
