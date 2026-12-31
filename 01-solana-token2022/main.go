// 无参数运行本地演示。传入订单参数后，只读查询 Solana Token-2022 交易。
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

// main 只读核对一笔 Solana Token-2022 直转是否符合订单。
// 核心问题是：指定付款人是否在指定网络上，把指定资产足额转进了我们控制的账户？
// 即使链上交易成功，也要核对收款账户的实际净增，最后由账本保证一笔交易只记一次。
//
// # 一、执行路径
//
//   - go run main.go → demo → verify。离线演示正常到账、Mint 不符、收款余额未增加。
//     样例里的地址和签名是占位符。此路径跳过 RPC，不能证明真实链上发生过转账。
//   - 带订单参数运行 → 读取并校验订单 → check 查询链上结果 → verify 核对交易
//     → balances 解析前后余额 → 返回 receipt 或错误。用 go run main.go -h 查看参数。
//
// # 二、先确定订单期望值，避免用待验交易给自己作证
//
// 服务端应提前保存网络标识、准入 Mint、精度、付款钱包、收款账户及其所有者、
// 预期净额和付款前的 finalized slot。命令行用参数模拟读取这些配置和订单数据。
// 若把交易里的 Mint、收款人和金额直接当成期望值，假币或转给别人的交易也能匹配。
// -account 是收款 Token Account 的地址，-owner 是控制该账户的钱包或程序派生地址。
// 同一钱包可以有多个代币账户，所以两者都要检查。
//
// # 三、区分交易签名、手续费支付者和代币付款人
//
// Solana 的每个必要签名人对序列化后的交易消息生成一个 64 字节 Ed25519 签名。
// 首签名 signatures[0] 属于支付网络手续费的账户，也用作交易 ID。-signature
// 接收该签名的 Base58 字符串。第三方可以代付网络费，因此首签名人可能与 -sender 不同。
// 例如 Bob 代付网络费，Alice 转出代币。用 Bob 的首签名查交易，同时要求 Alice
// 在 accountKeys 中标为 signer、是指令的 authority，且是转出账户前后的 owner。
// 本工具依赖 Solana 网络验签和可信 RPC 的解析结果，不在本地重建消息或执行验签。
// 签名是公开的，提交签名的人未必拥有付款钱包。订单归属要由业务系统独立确认。
// 参考 https://solana.com/docs/core/transactions/transaction-structure
//
// # 四、先确认链上执行结果，再核对指令
//
//   - check 从可信 HTTPS RPC 读取 getGenesisHash，与配置比对，防止混用测试网和主网。
//     同一个 RPC 也能伪造返回值，因此节点地址需由运营方配置，不能让付款人指定。
//   - 用首签名请求 getTransaction(finalized, jsonParsed)。查不到结果时暂缓入账，
//     稍后重查。模拟成功、广播返回签名、日志出现 Transfer 都不足以确认到账。
//   - verify 要求返回的首签名一致、slot 严格大于 AfterSlot、meta.err 明确为 null。
//     即使前面的指令打印了成功日志，整笔交易执行失败也要拒绝。
//   - 只接受官方 Token-2022 程序的一条 TransferChecked 或 TransferCheckedWithFee。
//     核对 Mint 地址、授权人和目标账户，拒绝自转。代币名称和图标不参与身份判断。
//     多指令、跨程序调用（CPI）、缺失内部指令记录等均留待复核，不能直接判定为欺诈。
//
// # 五、用同一笔交易的余额变化验证实收
//
// balances 用 accountIndex 从 message.accountKeys 取出真实地址，再匹配收付双方。
// preTokenBalances 和 postTokenBalances 的排列顺序可能不同，不能按数组位置相减。
// 前后都要核对代币程序、Mint、精度和 owner。余额缺失或重复时拒绝，不能把缺失当零。
// 使用 uiTokenAmount.amount 的十进制整数字符串，按 uint64 计算，避免浮点舍入。
// 先检查余额变化方向再相减，避免无符号整数下溢把余额减少误判为巨额入金。
//
//	付款前余额 - 付款后余额 = 指令转出总额
//	收款后余额 - 收款前余额 = 订单要求的净额（-net），且必须大于零
//	TransferCheckedWithFee 还要求：转出总额 - 预期净额 = 指令中的代币手续费
//
// 例：付款账户从 12000 减至 2000，代币手续费 100，收款账户从 500 增至 10400。
// 实收为 10400 - 500 = 9900 个最小单位。原有余额和被扣的手续费都不能记到本单。
//
// # 六、防止冒领和重复入账（由业务系统完成）
//
// AfterSlot 只能排除较早交易。相同付款人和金额仍可能对应多张订单，应提前绑定
// 每单独立的收款账户，或把原始签名交易的首签名与已认证用户的订单关联。
// MATCH 只表示本次核对通过。重复查询同一交易仍会匹配，receipt.Key 只是去重键。
// 当前策略一笔交易对应一张订单。生产记账时应在同一数据库事务中锁定待支付订单，
// 校验归属，对 (genesis_hash, signature) 和 order_id 分别设唯一约束，再更新余额
// 和订单状态。任何一步失败都回滚，避免并发请求重复入账。
// 本工具不写账本，也未审计冻结权限、永久代理等资产风险。余额增加不保证以后可转出。
func main() {
	// 只有完全不带参数时才运行演示，避免真实订单缺少参数时误报演示成功。
	if len(os.Args) == 1 {
		if err := demo(os.Stdout); err != nil {
			fail(err)
		}
		return
	}

	// 真实查询由订单提供比对基准。校验程序只需要公开地址和签名，无需私钥。
	var o order
	var net, slot, decimals string
	flag.StringVar(&o.Genesis, "genesis", "", "expected cluster genesis hash")
	flag.StringVar(&o.Signature, "signature", "", "first transaction signature")
	flag.StringVar(&slot, "after-slot", "", "last finalized slot recorded before payment (exclusive)")
	flag.StringVar(&o.Mint, "mint", "", "approved Token-2022 mint")
	flag.StringVar(&o.Sender, "sender", "", "expected paying wallet (signer)")
	flag.StringVar(&o.Destination, "account", "", "pre-existing destination token account")
	flag.StringVar(&o.Owner, "owner", "", "expected destination token account owner")
	flag.StringVar(&decimals, "decimals", "", "approved mint decimals")
	flag.StringVar(&net, "net", "", "expected net increase in raw token units, base 10")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "无参数运行离线演示。核查真实交易时，请设置 SOLANA_RPC_URL 并提供以下全部参数。")
		flag.PrintDefaults()
	}
	flag.Parse()

	// 强制按十进制解析，金额保留最小单位。先拒绝无效订单，再发起网络请求。
	var err error
	o.Net, err = strconv.ParseUint(net, 10, 64)
	if err != nil {
		fail("invalid -net, see -h")
	}
	o.AfterSlot, err = strconv.ParseUint(slot, 10, 64)
	if err != nil {
		fail("invalid -after-slot, see -h")
	}
	o.Decimals, err = strconv.Atoi(decimals)
	if err != nil || flag.NArg() != 0 {
		fail("invalid arguments, see -h")
	}
	if err := o.validate(); err != nil {
		fail(err)
	}

	// 限制单次请求时间，禁止自动跟随重定向，避免把查询发往其他节点。
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	got, err := check(context.Background(), client, os.Getenv("SOLANA_RPC_URL"), o)
	if err != nil {
		fail(err)
	}
	// 仅输出核对结果和可供账本使用的去重键，此处没有执行入账。
	fmt.Printf("MATCH (not credited) key=%s slot=%d net_raw=%d\n", got.Key, got.Slot, got.Net)
}

func fail(reason any) {
	fmt.Fprintln(os.Stderr, "NO CREDIT:", reason)
	os.Exit(1)
}

//go:embed testdata/transfer.json
var demoJSON []byte

func demo(w io.Writer) error {
	fmt.Fprintln(w, "Solana Token-2022 入金校验 · 本地模拟，不联网、不记账")
	o := order{
		Genesis: "cluster", Signature: "tx", AfterSlot: 100,
		Mint: "mint", Sender: "alice", Destination: "vault", Owner: "merchant",
		Decimals: 2, Net: 9900,
	}
	var tx transaction
	if err := json.Unmarshal(demoJSON, &tx); err != nil {
		return err
	}
	got, err := verify(tx, o)
	if err != nil {
		return fmt.Errorf("正常收款未通过校验: %w", err)
	}
	fmt.Fprintf(w, "[通过] 正常收款，余额 %d → %d，实收 %d 个最小单位\n", got.Before, got.After, got.Net)

	// 模拟同名代币。链上转账成功，但 Mint 与订单登记的地址不一致。
	other := o
	other.Mint = "different-mint"
	if _, err := verify(tx, other); err == nil {
		return errors.New("未能拦截 Mint 不匹配的交易")
	}
	fmt.Fprintln(w, "[拒绝] 假币，Mint 与订单不匹配")

	// 保留转账指令和扣款，将收款账户的期末余额改回原值。
	for i, b := range tx.Meta.PostTokenBalances {
		if b.Owner == o.Owner {
			tx.Meta.PostTokenBalances[i].UITokenAmount.Amount = strconv.FormatUint(got.Before, 10)
		}
	}
	if _, err := verify(tx, o); err == nil {
		return errors.New("未能拦截余额未增加的交易")
	}
	fmt.Fprintln(w, "[拒绝] 有转账指令，但收款账户余额未增加")
	return nil
}

// Load these expectations from trusted configuration and the original order.
type order struct {
	Genesis, Signature, Mint, Sender, Destination, Owner string
	Decimals                                             int
	AfterSlot, Net                                       uint64
}

type receipt struct {
	Key           string
	Slot, Net     uint64
	Before, After uint64
}

const token2022 = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"

type amount struct {
	Amount   string
	Decimals *uint8
}

func (a amount) raw(decimals int) (uint64, error) {
	if a.Decimals == nil || int(*a.Decimals) != decimals {
		return 0, errors.New("unexpected or missing decimals")
	}
	return strconv.ParseUint(a.Amount, 10, 64)
}

type balance struct {
	AccountIndex           *uint8
	Mint, Owner, ProgramID string
	UITokenAmount          amount
}

type accountKey struct {
	Pubkey           string
	Signer, Writable bool
}

type instruction struct {
	ProgramID string
	Parsed    struct {
		Type string
		Info struct {
			Source, Destination, Mint, Authority string
			TokenAmount, FeeAmount               amount
		}
	}
}

// jsonParsed includes resolved address lookup table keys in Message.AccountKeys.
type transaction struct {
	Slot        uint64
	Transaction struct {
		Signatures []string
		Message    struct {
			AccountKeys  []accountKey
			Instructions []instruction
		}
	}
	Meta struct {
		Err                                 json.RawMessage
		InnerInstructions                   []json.RawMessage
		PreTokenBalances, PostTokenBalances []balance
	}
}

func (o order) validate() error {
	if o.Genesis == "" || o.Signature == "" || o.AfterSlot == 0 || o.Mint == "" ||
		o.Sender == "" || o.Destination == "" || o.Owner == "" || o.Sender == o.Owner ||
		o.Decimals < 0 || o.Decimals > 255 || o.Net == 0 {
		return errors.New("incomplete or invalid order, see -h")
	}
	return nil
}

func verify(tx transaction, o order) (receipt, error) {
	if err := o.validate(); err != nil {
		return receipt{}, err
	}
	if len(tx.Transaction.Signatures) == 0 || tx.Transaction.Signatures[0] != o.Signature ||
		tx.Slot <= o.AfterSlot || string(tx.Meta.Err) != "null" {
		return receipt{}, errors.New("transaction failed, missing, stale or signature mismatch")
	}
	msg := tx.Transaction.Message
	senderSigned := false
	for _, key := range msg.AccountKeys {
		if key.Pubkey == o.Sender && key.Signer {
			senderSigned = true
		}
	}
	if !senderSigned {
		return receipt{}, errors.New("expected sender did not sign")
	}
	if len(msg.Instructions) != 1 || tx.Meta.InnerInstructions == nil || len(tx.Meta.InnerInstructions) != 0 {
		return receipt{}, errors.New("expected a single direct transfer with no inner instructions")
	}
	ix := msg.Instructions[0]
	info := ix.Parsed.Info
	if ix.ProgramID != token2022 || (ix.Parsed.Type != "transferChecked" && ix.Parsed.Type != "transferCheckedWithFee") ||
		info.Mint != o.Mint || info.Destination != o.Destination || info.Authority != o.Sender ||
		info.Source == "" || info.Source == info.Destination {
		return receipt{}, errors.New("unexpected program, instruction or transfer parties")
	}
	gross, err := info.TokenAmount.raw(o.Decimals)
	if err != nil || gross < o.Net {
		return receipt{}, errors.New("invalid transfer amount")
	}
	if ix.Parsed.Type == "transferCheckedWithFee" {
		fee, err := info.FeeAmount.raw(o.Decimals)
		if err != nil || gross-o.Net != fee {
			return receipt{}, errors.New("fee inconsistent with expected net amount")
		}
	}
	before, err := balances(msg.AccountKeys, tx.Meta.PreTokenBalances, info.Source, o)
	if err != nil {
		return receipt{}, fmt.Errorf("pre-transfer: %w", err)
	}
	after, err := balances(msg.AccountKeys, tx.Meta.PostTokenBalances, info.Source, o)
	if err != nil {
		return receipt{}, fmt.Errorf("post-transfer: %w", err)
	}
	if before.source <= after.source || before.source-after.source != gross {
		return receipt{}, errors.New("sender debit does not match transfer")
	}
	if after.destination <= before.destination || after.destination-before.destination != o.Net {
		return receipt{}, errors.New("recipient net increase does not match order")
	}
	return receipt{
		Key: o.Genesis + ":" + o.Signature, Slot: tx.Slot,
		Before: before.destination, After: after.destination, Net: after.destination - before.destination,
	}, nil
}

type pair struct{ source, destination uint64 }

func balances(keys []accountKey, rows []balance, source string, o order) (pair, error) {
	var result pair
	var haveSource, haveDestination bool
	for _, b := range rows {
		if b.AccountIndex == nil || int(*b.AccountIndex) >= len(keys) {
			return pair{}, errors.New("invalid balance account index")
		}
		key := keys[*b.AccountIndex]
		if b.ProgramID != token2022 || b.Mint != o.Mint || !key.Writable {
			return pair{}, errors.New("unexpected token program, mint or permissions")
		}
		value, err := b.UITokenAmount.raw(o.Decimals)
		if err != nil {
			return pair{}, err
		}
		switch {
		case key.Pubkey == source && b.Owner == o.Sender && !haveSource:
			result.source, haveSource = value, true
		case key.Pubkey == o.Destination && b.Owner == o.Owner && !haveDestination:
			result.destination, haveDestination = value, true
		default:
			return pair{}, errors.New("unexpected token account, owner or duplicate balance")
		}
	}
	if !haveSource || !haveDestination {
		return pair{}, errors.New("missing token balance")
	}
	return result, nil
}

func check(ctx context.Context, client *http.Client, endpoint string, o order) (receipt, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return receipt{}, errors.New("configure a trusted HTTPS endpoint in SOLANA_RPC_URL")
	}
	var genesis string
	if err := rpc(ctx, client, endpoint, "getGenesisHash", []any{}, &genesis); err != nil {
		return receipt{}, err
	}
	if genesis == "" || genesis != o.Genesis {
		return receipt{}, errors.New("wrong cluster")
	}
	params := []any{o.Signature, map[string]any{
		"commitment": "finalized", "encoding": "jsonParsed", "maxSupportedTransactionVersion": 0,
	}}
	var tx transaction
	if err := rpc(ctx, client, endpoint, "getTransaction", params, &tx); err != nil {
		return receipt{}, err
	}
	return verify(tx, o)
}

func rpc(ctx context.Context, client *http.Client, endpoint, method string, params []any, out any) error {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid RPC request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// An RPC provider's URL can contain credentials.
		return fmt.Errorf("%s: request failed", method)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", method, resp.StatusCode)
	}
	var reply struct {
		JSONRPC       string
		ID            int
		Error, Result json.RawMessage
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil || json.Unmarshal(data, &reply) != nil || reply.JSONRPC != "2.0" ||
		reply.ID != 1 || reply.Error != nil {
		return fmt.Errorf("%s: invalid response or RPC error", method)
	}
	if len(reply.Result) == 0 || string(reply.Result) == "null" {
		return fmt.Errorf("%s: no finalized result available", method)
	}
	return json.Unmarshal(reply.Result, out)
}
