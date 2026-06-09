package executor

import (
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

// routerABI is the minimal PancakeSwap/Uniswap V2 router surface the bot needs to
// buy and sell: the fee-tolerant native↔token and token↔token swaps, plus ERC20
// approve. The fee-on-transfer variants tolerate tokens that tax the transfer.
const routerABI = `[
  {"name":"swapExactETHForTokensSupportingFeeOnTransferTokens","type":"function","stateMutability":"payable",
   "inputs":[{"name":"amountOutMin","type":"uint256"},{"name":"path","type":"address[]"},{"name":"to","type":"address"},{"name":"deadline","type":"uint256"}],"outputs":[]},
  {"name":"swapExactTokensForETHSupportingFeeOnTransferTokens","type":"function","stateMutability":"nonpayable",
   "inputs":[{"name":"amountIn","type":"uint256"},{"name":"amountOutMin","type":"uint256"},{"name":"path","type":"address[]"},{"name":"to","type":"address"},{"name":"deadline","type":"uint256"}],"outputs":[]},
  {"name":"swapExactTokensForTokensSupportingFeeOnTransferTokens","type":"function","stateMutability":"nonpayable",
   "inputs":[{"name":"amountIn","type":"uint256"},{"name":"amountOutMin","type":"uint256"},{"name":"path","type":"address[]"},{"name":"to","type":"address"},{"name":"deadline","type":"uint256"}],"outputs":[]},
  {"name":"approve","type":"function","stateMutability":"nonpayable",
   "inputs":[{"name":"spender","type":"address"},{"name":"amount","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]}
]`

// routerABIParsed is parsed once at load; a failure means routerABI is malformed
// (a programmer error), so it panics rather than returning an impossible error.
var routerABIParsed = mustParseRouterABI()

func mustParseRouterABI() abi.ABI {
	parsed, err := abi.JSON(strings.NewReader(routerABI))
	if err != nil {
		panic("executor: invalid router ABI: " + err.Error())
	}
	return parsed
}

// swapTokensCalldata builds calldata to swap exactly amountIn of `in` for `out`
// via the direct [in, out] path, accepting at least amountOutMin. Used for both
// an ERC20-base buy (base→target) and its sell (target→base) — only the path
// direction differs. Requires a prior approve of `in` to the router.
func swapTokensCalldata(in, out, to common.Address, amountIn, amountOutMin, deadline *big.Int) ([]byte, error) {
	return routerABIParsed.Pack("swapExactTokensForTokensSupportingFeeOnTransferTokens",
		amountIn, amountOutMin, []common.Address{in, out}, to, deadline)
}

// buyNativeCalldata builds calldata to swap the native coin (sent as the tx value,
// not encoded here) for target via [wnative, target]. Used when the base is the
// chain's wrapped native — no approve needed.
func buyNativeCalldata(wnative, target, to common.Address, amountOutMin, deadline *big.Int) ([]byte, error) {
	return routerABIParsed.Pack("swapExactETHForTokensSupportingFeeOnTransferTokens",
		amountOutMin, []common.Address{wnative, target}, to, deadline)
}

// sellNativeCalldata builds calldata to swap exactly amountIn of target back to the
// native coin via [target, wnative]. Requires a prior approve of target.
func sellNativeCalldata(target, wnative, to common.Address, amountIn, amountOutMin, deadline *big.Int) ([]byte, error) {
	return routerABIParsed.Pack("swapExactTokensForETHSupportingFeeOnTransferTokens",
		amountIn, amountOutMin, []common.Address{target, wnative}, to, deadline)
}

// approveCalldata builds calldata to approve spender to move amount of the token
// it's sent to. The router needs this once per token before a token swap.
func approveCalldata(spender common.Address, amount *big.Int) ([]byte, error) {
	return routerABIParsed.Pack("approve", spender, amount)
}
