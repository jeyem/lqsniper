package chain

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

// TokenInfo holds resolved token metadata
type TokenInfo struct {
	Address  common.Address
	Name     string
	Symbol   string
	Decimals uint8
}

// function selectors
var (
	selectorSymbol   = []byte{0x95, 0xd8, 0x9b, 0x41} // symbol()
	selectorDecimals = []byte{0x31, 0x3c, 0xe5, 0x67} // decimals()
)

func FetchTokenInfo(ctx context.Context, client *ethclient.Client, addr common.Address) (*TokenInfo, error) {
	info := &TokenInfo{Address: addr}

	// fetch symbol
	symbol, err := callString(ctx, client, addr, selectorSymbol)
	if err != nil {
		// try bytes32 fallback — some old tokens use bytes32 instead of string
		symbol, err = callBytes32(ctx, client, addr, selectorSymbol)
		if err != nil {
			symbol = "UNKNOWN"
		}
	}
	info.Symbol = symbol

	// name() is intentionally NOT fetched — it costs a separate eth_call (plus a
	// bytes32 fallback) and never feeds any decision: scoring keys off the symbol
	// pattern, not the name. Alias Name to Symbol so display still has a value.
	info.Name = symbol

	// fetch decimals
	decimals, err := callUint8(ctx, client, addr, selectorDecimals)
	if err != nil {
		decimals = 18 // safe default for most tokens
	}
	info.Decimals = decimals

	return info, nil
}

// callString decodes a standard ABI-encoded string response
func callString(ctx context.Context, client *ethclient.Client, addr common.Address, selector []byte) (string, error) {
	raw, err := callContract(ctx, client, addr, selector)
	if err != nil {
		return "", err
	}
	// ABI string: offset (32 bytes) + length (32 bytes) + data
	if len(raw) < 96 {
		return "", fmt.Errorf("response too short: %d", len(raw))
	}
	// length is at offset 32
	length := new(big.Int).SetBytes(raw[32:64]).Uint64()
	if length == 0 || 64+length > uint64(len(raw)) {
		return "", fmt.Errorf("invalid string length: %d", length)
	}
	return string(raw[64 : 64+length]), nil
}

// callBytes32 handles non-standard tokens that return bytes32 for name/symbol
func callBytes32(ctx context.Context, client *ethclient.Client, addr common.Address, selector []byte) (string, error) {
	raw, err := callContract(ctx, client, addr, selector)
	if err != nil {
		return "", err
	}
	if len(raw) < 32 {
		return "", fmt.Errorf("response too short: %d", len(raw))
	}
	// trim null bytes
	result := strings.TrimRight(string(raw[:32]), "\x00")
	if result == "" {
		return "", fmt.Errorf("empty bytes32 response")
	}
	return result, nil
}

// callUint8 decodes a uint8 response (used for decimals)
func callUint8(ctx context.Context, client *ethclient.Client, addr common.Address, selector []byte) (uint8, error) {
	raw, err := callContract(ctx, client, addr, selector)
	if err != nil {
		return 0, err
	}
	if len(raw) < 32 {
		return 0, fmt.Errorf("response too short: %d", len(raw))
	}
	return uint8(new(big.Int).SetBytes(raw[24:32]).Uint64()), nil
}

func callContract(ctx context.Context, client *ethclient.Client, addr common.Address, selector []byte) ([]byte, error) {
	msg := ethereum.CallMsg{
		To:   &addr,
		Data: selector,
	}
	return client.CallContract(ctx, msg, nil)
}
