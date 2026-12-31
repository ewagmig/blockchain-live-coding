# 02 · BTC ↔ Ethereum WBTC 跨链桥

这个示例用 Solidity 管理订单和预存的 WBTC，用链下程序读取 Bitcoin Core 并把确认结果回传给合约。以太坊侧转移已有的 WBTC，交易对手方在 Bitcoin 侧收付 BTC。合约没有铸造或销毁 WBTC 的权限。

## 本地验证

从[仓库根目录](../README.md)进入本题目录。项目要求 Node.js 22.12 或更高版本，本地验证使用 Node.js 24 和 pnpm 11。

```sh
cd 02-btc-wbtc-bridge
pnpm install --frozen-lockfile
pnpm test
```

[测试](test/bridge.test.mjs) 通过 [compile.mjs](compile.mjs) 编译合约，使用 [fixture.mjs](test/fixture.mjs) 在内存 EVM 部署跨链桥和 [MockWBTC](test/MockWBTC.sol)。Bitcoin Core、以太坊 RPC 和签名账户由本地测试代码模拟。无需部署合约、连接主网或提供密钥。

测试把确认门槛设为 6 个区块，延迟设为 60 秒，通过推进模拟时钟验证。重点看确认不足时是否阻止结算，以及 BTC 交易离开主链又重新入块后，用户和资金池的 WBTC 余额是否只变动一次。

## 从订单追到确认回调

1. **锁定资金**。[WbtcBridge.sol](contracts/WbtcBridge.sol) 的 `openDeposit` 为 BTC 入金订单预留 WBTC，并绑定独立的 BTC 收款脚本。反向提现时，`requestWithdrawal` 转入用户的 WBTC。用户可在 `acceptWithdrawal` 前取消。链下托管方需等待接受事件在以太坊最终确认后再付款。
2. **核对 BTC 输出**。[bitcoin.mjs](bitcoin.mjs) 的 `scanBitcoin` 检查节点网络和同步状态，按收款脚本、金额和确认深度筛选。提现还要求匹配托管记录中的 `txid` 和输出序号 `vout`。缺少 RPC 数据时不能据此判定回滚。
3. **两次确认**。[scan.mjs](scan.mjs) 的 `prepare` 读取以太坊已最终确认的订单，构造回调并通过 `eth_call` 预检。第一次 `observe` 绑定 BTC 输出、区块和订单轮次。延迟期过后，再扫同一输出，符合条件才调用 `finalize`。入金向用户转出 WBTC，提现解除库存预留。
4. **核对回执**。`submit` 需要注入授权签名人。`verifyCallback` 检查以太坊回执、区块归属、最终确认高度以及匹配订单的合约事件。`pnpm scan` 只为一张订单执行一次查询，输出等待原因或待签名的调用数据，不会自动提交。

## 链重组后怎样平账

检测到已记录高度的 BTC 区块哈希变化时，预言机调用 `reportReorg`。订单回到 `Waiting` 并递增 `round`，旧轮次的回调失效。

| 回滚发生时 | 账务处理 | 恢复条件 |
| --- | --- | --- |
| 尚未结算 | 保留 `reserved` 预留额 | 重新满足确认深度和延迟要求 |
| 已付 WBTC，BTC 入金消失 | 记录 `missingDeposits` | BTC 重新确认，或通过 `coverLostDeposit` 实际补入等额 WBTC |
| 已完成提现，BTC 付款消失 | 记录 `unpaidBtc` | 托管方核对付款记录，确认对应 BTC 输出有效后消除欠款 |

有缺口时暂停新订单和普通结算。修复已结算的订单只冲减欠款，不重复释放 WBTC。若以太坊侧区块发生变化，扫描器有一致性检查，但本示例没有实现跨两条链的自动对账和赔付。

## 信任边界

合约依赖指定预言机提供 BTC 观测结果，无法独立验证 Bitcoin 共识。真实 BTC 付款、持续调度、签名密钥管理和资金储备由外部系统负责。请勿用这个演示托管真实资产。
