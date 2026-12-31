# 01 · Solana Token-2022 防假入金

本工具只读。它检查已上链的交易能否匹配一笔预先登记的单签直转订单。无需提供私钥或助记词。

## 本地演示

请使用 Go 1.26.3 或兼容的更新版本。先从[仓库根目录](../README.md)进入本题目录，下面的命令都在这里执行。

```sh
cd 01-solana-token2022
```

从 [main.go](main.go) 的 `main` 函数开始阅读。无参数运行会调用 `demo`，带订单参数运行会调用 `check`。两条路径共用 `verify` 核对交易、用 `balances` 对比实际扣款和到账。

```sh
go run main.go
```

不带参数时，程序使用 [本地样例](testdata/transfer.json) 演示三种结果。正常收款应通过，假 Mint 和收款余额未增加都应被拒绝。演示不会联网、发送交易或记账。

运行全部测试和查看命令行参数可用以下命令。

```sh
go test ./...
go run main.go -h
```

## 构建和发送前

1. 从服务端配置读取网络的 genesis hash、准入 Mint、精度和己方控制的收款 Token Account 及其 owner。确认账户已初始化、可转出，检查冻结权限、账户委托和 Mint 扩展。未经审核的 [PermanentDelegate](https://solana.com/docs/tokens/extensions/permanent-delegate) 可以转走或销毁已到账资产。本工具不做资产准入审计。
2. 在订单中保存已验证的付款钱包、预期实收最小单位数、付款前的 finalized slot。为订单分配独立收款账户，或将原始签名交易的首签名绑定到订单。相同付款人、相同金额和时间范围可能同时匹配多笔订单。不要允许客户用公开签名自行指定入账用户。
3. 构建单条 Token-2022 `TransferChecked`，需锁定手续费时使用 [TransferCheckedWithFee](https://solana.com/docs/tokens/extensions/transfer-fees)。签名前核对完整消息，包括所有指令和地址查找表解析后的地址。可以用 [simulateTransaction](https://solana.com/docs/rpc/http/simulatetransaction) 预检。模拟、发送成功或出现转账日志都不能触发记账。

## 上链后

把 `SOLANA_RPC_URL` 设为运营方信任的 HTTPS RPC，其余变量从配置和原订单读取。请勿从待验交易反推期望值。

```sh
go run main.go \
  -genesis "$GENESIS_HASH" -signature "$SIGNATURE" -after-slot "$AFTER_SLOT" \
  -mint "$MINT" -decimals "$DECIMALS" -sender "$SENDER" \
  -account "$DESTINATION_TOKEN_ACCOUNT" -owner "$DESTINATION_OWNER" -net "$NET_RAW"
```

命令先核对网络，再请求 [getTransaction](https://solana.com/docs/rpc/http/gettransaction) 的 `finalized`、`jsonParsed` 结果。用 [accountIndex](https://solana.com/docs/rpc/json-structures) 定位前后余额，核对付款账户实际扣款和收款账户实际净增。金额只用十进制整数。例如扣款 10000、扣费 100、收款余额从 500 增至 10400，传入 `-net 9900`。

- `MATCH` 表示链上证据符合输入。命令可重复运行，**不会保存去重记录或记账**。
- `NO CREDIT` 表示当前不能自动入账。缺少最终结果时稍后重查。新建账户、多指令（含优先费指令）、多签、代理和 CPI（含 Transfer Hook）交易需另行复核。拒绝自动处理并不代表对方造假。

## 记账边界

当前策略每笔交易最多对应一笔入金。账本应在同一数据库事务中锁定并核对待支付订单，插入具有唯一约束的 `(genesis_hash, signature)` 和唯一的 `order_id`，再增加余额并更新订单状态。若记录已存在、订单不匹配或任何一步失败，整笔回滚。只在应用内先查后写会留下并发重复入账的风险。
