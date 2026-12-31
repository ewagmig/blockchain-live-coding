package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestOfflineDemo(t *testing.T) {
	var out bytes.Buffer
	if err := demo(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"本地模拟", "[通过] 正常收款", "实收 9900", "[拒绝] 假币", "余额未增加"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
}

func exampleOrder() order {
	return order{
		Genesis: "cluster", Signature: "tx", AfterSlot: 100,
		Mint: "mint", Sender: "alice", Destination: "vault", Owner: "merchant",
		Decimals: 2, Net: 9900,
	}
}

func fixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFinalizedTransferWithFee(t *testing.T) {
	tx := fixture(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Method string
			Params []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		switch q.Method {
		case "getGenesisHash":
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":"cluster"}`)
		case "getTransaction":
			if len(q.Params) != 2 || string(q.Params[0]) != `"tx"` {
				t.Errorf("unexpected params: %s", q.Params)
				return
			}
			var opts map[string]any
			if json.Unmarshal(q.Params[1], &opts) != nil || opts["commitment"] != "finalized" ||
				opts["encoding"] != "jsonParsed" || opts["maxSupportedTransactionVersion"] != float64(0) {
				t.Errorf("unexpected getTransaction options: %s", q.Params[1])
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, tx)
		default:
			t.Errorf("unexpected RPC method %q", q.Method)
		}
	}))
	defer server.Close()
	got, err := check(context.Background(), server.Client(), server.URL, exampleOrder())
	if err != nil || got.Net != 9900 || got.Key != "cluster:tx" || got.Slot != 101 {
		t.Fatalf("receipt = %+v, error = %v", got, err)
	}
	o := exampleOrder()
	o.Genesis = "other"
	if _, err := check(t.Context(), server.Client(), server.URL, o); err == nil {
		t.Fatal("accepted another cluster")
	}
}

func exampleTx(t *testing.T) transaction {
	t.Helper()
	var tx transaction
	if err := json.Unmarshal([]byte(fixture(t)), &tx); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestRejectSuspectTransfers(t *testing.T) {
	tests := map[string]func(*transaction){
		"wrong tx":                   func(x *transaction) { x.Transaction.Signatures = []string{"other", "tx"} },
		"old payment":                func(x *transaction) { x.Slot = 100 },
		"failure after transfer log": func(x *transaction) { x.Meta.Err = json.RawMessage(`{"InstructionError":[0,"InvalidArgument"]}`) },
		"no status":                  func(x *transaction) { x.Meta.Err = nil },
		"no signer":                  func(x *transaction) { x.Transaction.Message.AccountKeys[0].Signer = false },
		"wrong signer":               func(x *transaction) { x.Transaction.Message.AccountKeys[0].Pubkey = "other" },
		"fake program":               func(x *transaction) { x.Transaction.Message.Instructions[0].ProgramID = "fake" },
		"mint instead of transfer":   func(x *transaction) { x.Transaction.Message.Instructions[0].Parsed.Type = "mintToChecked" },
		"wrong destination":          func(x *transaction) { x.Transaction.Message.Instructions[0].Parsed.Info.Destination = "other" },
		"wrong authority":            func(x *transaction) { x.Transaction.Message.Instructions[0].Parsed.Info.Authority = "other" },
		"wrong lookup address":       func(x *transaction) { x.Transaction.Message.AccountKeys[4].Pubkey = "other" },
		"self transfer":              func(x *transaction) { x.Transaction.Message.Instructions[0].Parsed.Info.Source = "vault" },
		"fake mint":                  func(x *transaction) { x.Meta.PostTokenBalances[0].Mint = "copy" },
		"wrong token program":        func(x *transaction) { x.Meta.PreTokenBalances[1].ProgramID = "other" },
		"owner changed":              func(x *transaction) { x.Meta.PostTokenBalances[0].Owner = "other" },
		"unrelated sender":           func(x *transaction) { x.Meta.PreTokenBalances[0].Owner = "other" },
		"missing pre":                func(x *transaction) { x.Meta.PreTokenBalances = x.Meta.PreTokenBalances[:1] },
		"missing post":               func(x *transaction) { x.Meta.PostTokenBalances = nil },
		"duplicate": func(x *transaction) {
			x.Meta.PostTokenBalances = append(x.Meta.PostTokenBalances, x.Meta.PostTokenBalances[0])
		},
		"bad index":        func(x *transaction) { *x.Meta.PostTokenBalances[0].AccountIndex = 99 },
		"missing index":    func(x *transaction) { x.Meta.PostTokenBalances[0].AccountIndex = nil },
		"wrong decimals":   func(x *transaction) { *x.Meta.PostTokenBalances[0].UITokenAmount.Decimals = 9 },
		"missing decimals": func(x *transaction) { x.Meta.PostTokenBalances[0].UITokenAmount.Decimals = nil },
		"no increase":      func(x *transaction) { x.Meta.PostTokenBalances[0].UITokenAmount.Amount = "500" },
		"decrease":         func(x *transaction) { x.Meta.PostTokenBalances[0].UITokenAmount.Amount = "10" },
		"short payment":    func(x *transaction) { x.Meta.PostTokenBalances[0].UITokenAmount.Amount = "10399" },
		"wrong fee":        func(x *transaction) { x.Transaction.Message.Instructions[0].Parsed.Info.FeeAmount.Amount = "0" },
		"no debit":         func(x *transaction) { x.Meta.PostTokenBalances[1].UITokenAmount.Amount = "12000" },
		"overflow":         func(x *transaction) { x.Meta.PostTokenBalances[0].UITokenAmount.Amount = "18446744073709551616" },
		"extra instruction": func(x *transaction) {
			x.Transaction.Message.Instructions = append(x.Transaction.Message.Instructions, instruction{})
		},
		"hook":        func(x *transaction) { x.Meta.InnerInstructions = []json.RawMessage{json.RawMessage(`{"index":0}`)} },
		"unknown CPI": func(x *transaction) { x.Meta.InnerInstructions = nil },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			tx := exampleTx(t)
			change(&tx)
			if got, err := verify(tx, exampleOrder()); err == nil || got != (receipt{}) {
				t.Fatalf("unsafe receipt: %+v, err=%v", got, err)
			}
		})
	}
}

func TestTransferCheckedLargeBalance(t *testing.T) {
	tx := exampleTx(t)
	o := exampleOrder()
	o.Net = 10000
	ix := &tx.Transaction.Message.Instructions[0]
	ix.Parsed.Type = "transferChecked"
	ix.Parsed.Info.FeeAmount = amount{}
	tx.Meta.PreTokenBalances[1].UITokenAmount.Amount = "18446744073709541615"
	tx.Meta.PostTokenBalances[0].UITokenAmount.Amount = "18446744073709551615"
	got, err := verify(tx, o)
	if err != nil || got.Net != o.Net {
		t.Fatalf("receipt = %+v, err = %v", got, err)
	}
}

func TestUnboundOrder(t *testing.T) {
	for name, remove := range map[string]func(*order){
		"no time bound": func(o *order) { o.AfterSlot = 0 },
		"no mint":       func(o *order) { o.Mint = "" },
		"no amount":     func(o *order) { o.Net = 0 },
		"no sender":     func(o *order) { o.Sender = "" },
		"no decimals":   func(o *order) { o.Decimals = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			o := exampleOrder()
			remove(&o)
			if got, err := verify(exampleTx(t), o); err == nil || got != (receipt{}) {
				t.Fatalf("accepted incomplete order: %+v", o)
			}
		})
	}
}

func TestUnconfirmedOrUnavailable(t *testing.T) {
	for _, payload := range []string{
		`{"jsonrpc":"2.0","id":1,"result":null}`,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32000},"result":` + fixture(t) + `}`,
		`{"jsonrpc":"2.0","id":1,"result":{"value":{"err":null}}}`,
	} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var q struct{ Method string }
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			if q.Method == "getGenesisHash" {
				fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":"cluster"}`)
				return
			}
			fmt.Fprint(w, payload)
		}))
		got, err := check(t.Context(), server.Client(), server.URL, exampleOrder())
		server.Close()
		if err == nil || got != (receipt{}) {
			t.Fatalf("unexpected receipt: %+v", got)
		}
	}
}
