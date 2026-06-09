package executor

import (
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/google/uuid"
)

// Encrypt turns a hex private key (e.g. exported from MetaMask / Trust Wallet)
// into an encrypted V3 keystore JSON locked with passphrase — the format the bot
// loads via New. The raw key is consumed here and never written to disk in the
// clear. Returns the keystore JSON and the wallet address it derives, so the
// caller can confirm it matches the wallet shown in the mobile app.
func Encrypt(hexKey, passphrase string) ([]byte, common.Address, error) {
	priv, err := crypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(hexKey), "0x"))
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("executor: invalid private key: %w", err)
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("executor: uuid: %w", err)
	}
	key := &keystore.Key{
		Id:         id,
		Address:    crypto.PubkeyToAddress(priv.PublicKey),
		PrivateKey: priv,
	}
	out, err := keystore.EncryptKey(key, passphrase, keystore.StandardScryptN, keystore.StandardScryptP)
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("executor: encrypt keystore: %w", err)
	}
	return out, key.Address, nil
}
