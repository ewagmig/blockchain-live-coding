# 区块链 Live Coding

两道题各自包含实现、运行说明和测试。默认演示与测试都使用本地数据，无需钱包、私钥或公共链节点。

| 题目 | 评审重点 | 源码与测试 |
| --- | --- | --- |
| [01 · Solana Token-2022 防假入金](01-solana-token2022/) | 如何核对付款人、资产、收款账户和扣费后的实际到账金额 | [Go 校验器](01-solana-token2022/main.go) · [测试](01-solana-token2022/main_test.go) |
| [02 · BTC ↔ Ethereum WBTC 跨链桥](02-btc-wbtc-bridge/) | 如何将 BTC 确认结果回传给 Solidity，以及链重组后如何处理资金缺口 | [合约](02-btc-wbtc-bridge/contracts/WbtcBridge.sol) · [扫块](02-btc-wbtc-bridge/bitcoin.mjs) · [回调](02-btc-wbtc-bridge/scan.mjs) · [测试](02-btc-wbtc-bridge/test/bridge.test.mjs) |

## 从仓库根目录运行

### 01 · Go 1.26.3

```sh
go -C 01-solana-token2022 run .
go -C 01-solana-token2022 test ./...
```

正常收款应显示净增 9900 个最小单位。Mint 不匹配和余额未增加的样例都应被拒绝。程序只做核对，业务账本需另行处理去重和记账。

### 02 · Node.js 22.12+ 和 pnpm

```sh
pnpm --dir 02-btc-wbtc-bridge install --frozen-lockfile
pnpm --dir 02-btc-wbtc-bridge test
```

测试在本地 EVM 中运行合约，用模拟的 Bitcoin Core 数据重现结算和链重组。示例采用 WBTC 库存池和受信任的预言机，未接入真实 BTC 托管付款。
