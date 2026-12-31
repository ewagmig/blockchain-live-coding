import { pathToFileURL } from 'node:url';
import { getAddress, Interface, JsonRpcProvider } from 'ethers';
import { localBitcoinCore, scanBitcoin } from './bitcoin.mjs';
import { compile } from './compile.mjs';

const MAIN_WBTC = '0x2260FAC5E5542a773Aa44fBCfeDf7C193bc2C599';
const EVENTS = { observe: 'Observed', finalize: 'Settled', reportReorg: 'Reorg' };

// Read the order at Ethereum finality. Never take a recipient or amount from a claimant.
export async function prepare({ eth, btc, abi, bridge, id, chain, from, payout }) {
  const chainId = BigInt(await eth('eth_chainId'));
  if (!(chain === 'main' && chainId === 1n || chain === 'regtest' && chainId === 31337n))
    throw Error('Network pair not allowed');
  const to = getAddress(bridge);
  const iface = new Interface(abi);
  const anchor = await eth('eth_getBlockByNumber', 'finalized', false);
  if (!anchor?.hash || !anchor.number) throw Error('No Ethereum finality');
  async function read(name, args = [], tag = anchor.number) {
    const data = iface.encodeFunctionData(name, args);
    const result = await eth('eth_call', { to, data }, tag);
    return iface.decodeFunctionResult(name, result)[0];
  }
  if (chain === 'main' && await read('wbtc') !== MAIN_WBTC) throw Error('Wrong WBTC token');
  const oracle = await read('oracle');
  const order = await read('getOrder', [id]);
  const action = await scanBitcoin(btc, order, {
    chain, from, payout, depth: Number(await read('minConfirmations')), now: BigInt(anchor.timestamp)
  });
  if (action.wait) return action;

  const current = await read('getOrder', [id], 'latest');
  if (current.some((value, i) => value !== order[i])) return { wait: 'Ethereum state in flight' };
  if (action.method !== 'reportReorg' && !order.disputed && await read('paused', [], 'latest'))
    return { wait: 'bridge paused' };
  const anchorAgain = await eth('eth_getBlockByNumber', anchor.number, false);
  if (anchorAgain?.hash !== anchor.hash) throw Error('Ethereum anchor changed, stop and reconcile');
  const data = iface.encodeFunctionData(action.method, [id, order.round, action.evidence]);
  // Preflight as the oracle. This is an eth_call, not a signed transaction.
  await eth('eth_call', { from: oracle, to, data }, 'latest');
  return { ...action, chainId, id, round: order.round, oracle, tx: { to, data, value: 0n } };
}

// Inject an authorized wallet adapter. For a Safe, propose/sign/execute its inner call
// and supply the outer transaction hash to verifyCallback after finality.
export async function submit(plan, signer) {
  if (plan.wait) throw Error('No callback due');
  if (getAddress(await signer.getAddress()) !== plan.oracle ||
      (await signer.provider.getNetwork()).chainId !== plan.chainId)
    throw Error('Wrong signer or network');
  const tx = await signer.sendTransaction({ ...plan.tx, chainId: plan.chainId });
  return tx.hash;
}

// Check the bridge event as well as the receipt. An outer Safe call can succeed
// even when its inner call fails. Retry later while the receipt is unfinalized.
export async function verifyCallback(eth, abi, plan, txHash) {
  if (BigInt(await eth('eth_chainId')) !== plan.chainId) throw Error('Wrong Ethereum network');
  const receipt = await eth('eth_getTransactionReceipt', txHash);
  if (!receipt) return false;
  if (BigInt(receipt.status) !== 1n) throw Error('Ethereum callback reverted');
  const head = await eth('eth_getBlockByNumber', 'finalized', false);
  if (!head || BigInt(head.number) < BigInt(receipt.blockNumber)) return false;
  const block = await eth('eth_getBlockByNumber', receipt.blockNumber, false);
  if (block?.hash !== receipt.blockHash) return false;
  const iface = new Interface(abi);
  const ok = receipt.logs.some(log => {
    if (getAddress(log.address) !== plan.tx.to || log.removed) return false;
    const event = iface.parseLog(log);
    if (event?.name !== EVENTS[plan.method] || event.args.id !== plan.id) return false;
    const a = event.args, p = plan.evidence;
    if (plan.method === 'reportReorg')
      return a.oldBlockHash === p && a.newRound === plan.round + 1n;
    return a.txid === p.txid && a.vout === BigInt(p.vout) &&
      a.blockHash === p.blockHash && a.round === plan.round;
  });
  if (!ok) throw Error('Missing matching bridge event');
  return true;
}

// Read-only CLI. No private keys, automatic signing, broadcasting or Bitcoin spending.
if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const env = process.env;
  for (const key of ['ETH_RPC', 'BTC_RPC', 'BTC_COOKIE', 'BTC_CHAIN', 'BRIDGE', 'ORDER_ID'])
    if (!env[key]) throw Error('Missing ' + key);
  const provider = new JsonRpcProvider(env.ETH_RPC);
  try {
    const plan = await prepare({
      eth: (method, ...params) => provider.send(method, params),
      btc: localBitcoinCore(env.BTC_RPC, env.BTC_COOKIE),
      abi: compile().WbtcBridge.abi, bridge: env.BRIDGE, id: BigInt(env.ORDER_ID),
      chain: env.BTC_CHAIN, from: Number(env.BTC_FROM),
      payout: env.PAYOUT_TXID ? { txid: '0x' + env.PAYOUT_TXID, vout: Number(env.PAYOUT_VOUT) } : undefined
    });
    console.log(JSON.stringify(plan, (_, v) => typeof v === 'bigint' ? v.toString() : v, 2));
  } finally {
    provider.destroy();
  }
}
