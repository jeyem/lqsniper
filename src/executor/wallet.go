// Package executor is the real on-chain trading identity: a wallet that signs and
// (in later slices) submits swap transactions. This first slice is read-only — it
// unlocks the key and reads balances, so the bot can see what capital it actually
// holds before it ever spends. The key lives in an encrypted keystore file (path
// in config); the passphrase comes from the environment, never from disk.
package executor

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

// Wallet is the bot's signing identity and on-chain balance reader. It holds the
// decrypted private key and derived address and reuses the shared ethclient — it
// never dials its own. Spending lands in a later slice; here it only reads.
type Wallet struct {
	client *ethclient.Client
	key    *ecdsa.PrivateKey
	addr   common.Address
}

// balanceOfSelector is keccak256("balanceOf(address)")[:4].
var balanceOfSelector = []byte{0x70, 0xa0, 0x82, 0x31}

// New unlocks a V3 keystore JSON with the passphrase and builds the wallet. The
// decrypted key never leaves this process; a wrong passphrase fails loudly here.
func New(client *ethclient.Client, keystoreJSON []byte, passphrase string) (*Wallet, error) {
	key, err := keystore.DecryptKey(keystoreJSON, passphrase)
	if err != nil {
		return nil, fmt.Errorf("executor: unlock keystore: %w", err)
	}
	return &Wallet{client: client, key: key.PrivateKey, addr: key.Address}, nil
}

// Address is the wallet's public address.
func (w *Wallet) Address() common.Address { return w.addr }

// NativeBalance returns the wallet's native-coin (BNB) balance in wei.
func (w *Wallet) NativeBalance(ctx context.Context) (*big.Int, error) {
	return w.client.BalanceAt(ctx, w.addr, nil)
}

// TokenBalance returns the wallet's ERC20 balance of token in wei, via balanceOf.
func (w *Wallet) TokenBalance(ctx context.Context, token common.Address) (*big.Int, error) {
	data := append(append([]byte{}, balanceOfSelector...), common.LeftPadBytes(w.addr.Bytes(), 32)...)
	out, err := w.client.CallContract(ctx, ethereum.CallMsg{To: &token, Data: data}, nil)
	if err != nil {
		return nil, fmt.Errorf("executor: balanceOf %s: %w", token.Hex(), err)
	}
	return new(big.Int).SetBytes(out), nil
}
