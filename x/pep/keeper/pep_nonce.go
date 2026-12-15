package keeper

import (
	"context"

	storetypes "cosmossdk.io/store/types"
	"github.com/Fairblock/fairyring/x/pep/types"
	"github.com/cosmos/cosmos-sdk/runtime"

	"cosmossdk.io/store/prefix"
)

// SetPepNonce set a specific pepNonce in the store from its index
func (k Keeper) SetPepNonce(ctx context.Context, pepNonce types.PepNonce) {
	storeAdapter := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store := prefix.NewStore(storeAdapter, types.KeyPrefix(types.PepNonceKeyPrefix))
	b := k.cdc.MustMarshal(&pepNonce)
	store.Set(types.PepNonceKey(
		pepNonce.Address,
	), b)
}

// GetPepNonce returns the next expected nonce, with a read-only default of 1.
func (k Keeper) GetPepNonce(
	ctx context.Context,
	address string,

) (val types.PepNonce, found bool) {
	storeAdapter := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store := prefix.NewStore(storeAdapter, types.KeyPrefix(types.PepNonceKeyPrefix))

	b := store.Get(types.PepNonceKey(
		address,
	))
	if b == nil {
		initNonce := types.PepNonce{
			Address: address,
			Nonce:   1,
		}
		return initNonce, true
	}

	k.cdc.MustUnmarshal(b, &val)
	return val, true
}

// RemovePepNonce removes a pepNonce from the store
func (k Keeper) RemovePepNonce(
	ctx context.Context,
	address string,

) {
	storeAdapter := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store := prefix.NewStore(storeAdapter, types.KeyPrefix(types.PepNonceKeyPrefix))
	store.Delete(types.PepNonceKey(
		address,
	))
}

// GetAllPepNonce returns all pepNonce
func (k Keeper) GetAllPepNonce(ctx context.Context) (list []types.PepNonce) {
	storeAdapter := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store := prefix.NewStore(storeAdapter, types.KeyPrefix(types.PepNonceKeyPrefix))
	iterator := storetypes.KVStorePrefixIterator(store, []byte{})

	defer iterator.Close()

	for ; iterator.Valid(); iterator.Next() {
		var val types.PepNonce
		k.cdc.MustUnmarshal(iterator.Value(), &val)
		list = append(list, val)
	}

	return
}
