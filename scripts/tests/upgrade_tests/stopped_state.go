package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"

	storelog "cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	cometdb "github.com/cometbft/cometbft-db"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	cosmosdb "github.com/cosmos/cosmos-db"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

type blockEvidence struct {
	Height    int64  `json:"height"`
	BlockHash string `json:"block_hash"`
	AppHash   string `json:"app_hash,omitempty"`
}

type stoppedState struct {
	AppHeight   int64           `json:"app_height"`
	AppHash     string          `json:"app_hash"`
	StateHeight int64           `json:"state_height"`
	BlockHeight int64           `json:"block_height"`
	Blocks      []blockEvidence `json:"blocks"`
}

func readState(dataDir string, fromHeight int64) (stoppedState, error) {
	var evidence stoppedState
	options := &opt.Options{ReadOnly: true, ErrorIfMissing: true}
	application, err := cosmosdb.NewGoLevelDBWithOpts("application", dataDir, options)
	if err != nil {
		return evidence, err
	}
	defer application.Close()

	stateDB, err := cometdb.NewGoLevelDBWithOpts("state", dataDir, options)
	if err != nil {
		return evidence, err
	}
	defer stateDB.Close()

	blockDB, err := cometdb.NewGoLevelDBWithOpts("blockstore", dataDir, options)
	if err != nil {
		return evidence, err
	}
	defer blockDB.Close()

	blockStore := store.NewBlockStore(blockDB)
	consensus, err := state.NewStore(stateDB, state.StoreOptions{}).Load()
	if err != nil {
		return evidence, err
	}
	multiStore := rootmulti.NewStore(application, storelog.NewNopLogger(), metrics.NewNoOpMetrics())
	evidence.AppHeight = rootmulti.GetLatestVersion(application)
	evidence.StateHeight = consensus.LastBlockHeight
	evidence.BlockHeight = blockStore.Height()
	// CometBFT can save its next block before the application or consensus
	// state finishes committing it. Its restart handshake reconciles that tail.
	if evidence.StateHeight < fromHeight || evidence.AppHeight < evidence.StateHeight ||
		evidence.AppHeight > evidence.BlockHeight || evidence.BlockHeight > evidence.StateHeight+1 {
		return evidence, fmt.Errorf("unexpected stopped heights: app=%d state=%d blockstore=%d (minimum %d)",
			evidence.AppHeight, evidence.StateHeight, evidence.BlockHeight, fromHeight)
	}
	for height := fromHeight; height <= evidence.BlockHeight; height++ {
		meta := blockStore.LoadBlockMeta(height)
		if meta == nil || len(meta.BlockID.Hash) == 0 {
			return evidence, fmt.Errorf("missing block metadata at %d", height)
		}
		entry := blockEvidence{Height: height, BlockHash: fmt.Sprintf("%X", meta.BlockID.Hash)}
		if height <= evidence.AppHeight {
			info, err := multiStore.GetCommitInfo(height)
			if err != nil {
				return evidence, fmt.Errorf("app commit %d: %w", height, err)
			}
			entry.AppHash = fmt.Sprintf("%X", info.Hash())
		}
		if height == evidence.StateHeight &&
			(entry.AppHash != fmt.Sprintf("%X", consensus.AppHash) ||
				entry.BlockHash != fmt.Sprintf("%X", consensus.LastBlockID.Hash)) {
			return evidence, fmt.Errorf("consensus state disagrees with app or blockstore at %d", height)
		}
		if height == evidence.AppHeight {
			evidence.AppHash = entry.AppHash
		}
		evidence.Blocks = append(evidence.Blocks, entry)
	}
	return evidence, nil
}

func main() {
	if len(os.Args) != 3 {
		log.Fatal("usage: stopped-state DATA_DIR FROM_HEIGHT")
	}
	height, err := strconv.ParseInt(os.Args[2], 10, 64)
	if err != nil || height < 1 {
		log.Fatal("FROM_HEIGHT must be a positive integer")
	}
	evidence, err := readState(os.Args[1], height)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(evidence); err != nil {
		log.Fatal(err)
	}
}
