import { readFileSync } from 'node:fs';
import { keccak256, parseUnits } from 'ethers';

export const State = Object.freeze({
  None: 0, Requested: 1, Waiting: 2, Pending: 3, Settled: 4, Cancelled: 5, Covered: 6
});

// Bitcoin Core emits fixed-point JSON numbers. Keep each original decimal literal.
export function parseCore(text) {
  return JSON.parse(text, (key, value, context) =>
    key === 'value' && typeof value === 'number' ? context.source : value);
}

export function localBitcoinCore(url, cookiePath) {
  const endpoint = new URL(url);
  if (endpoint.protocol !== 'http:' || !['127.0.0.1', '[::1]'].includes(endpoint.hostname)
      || endpoint.username || endpoint.password) throw Error('Use a loopback Bitcoin Core RPC');
  return async (method, ...params) => {
    const cookie = readFileSync(cookiePath, 'utf8').trim();
    const response = await fetch(endpoint, {
      method: 'POST', redirect: 'error', signal: AbortSignal.timeout(30000),
      headers: { 'Content-Type': 'application/json',
        Authorization: 'Basic ' + Buffer.from(cookie).toString('base64') },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params })
    });
    if (!response.ok) throw Error('Bitcoin RPC HTTP ' + response.status);
    const body = parseCore(await response.text());
    if (body.id !== 1 || body.error || body.result == null) throw Error('Bitcoin RPC failed: ' + method);
    return body.result;
  };
}

function hash(hex) {
  if (!/^[0-9a-f]{64}$/.test(hex)) throw Error('Invalid Bitcoin hash');
  return '0x' + hex;
}

function matches(block, order, expected) {
  const found = [];
  for (const tx of block.tx) {
    if (tx.vin[0].coinbase !== undefined) continue;
    if (expected && hash(tx.txid) !== expected.txid) continue;
    for (const out of tx.vout) {
      if (expected && out.n !== expected.vout) continue;
      if (keccak256('0x' + out.scriptPubKey.hex) !== order.scriptHash) continue;
      if (typeof out.value !== 'string' || !/^\d+(\.\d{1,8})?$/.test(out.value))
        throw Error('Invalid BTC decimal literal');
      const sats = parseUnits(out.value, 8);
      if (sats !== order.sats) continue;
      found.push({
        txid: hash(tx.txid), vout: out.n, blockHash: hash(block.hash),
        height: block.height, confirmations: block.confirmations, sats, scriptHash: order.scriptHash
      });
    }
  }
  return found;
}

// One pass over a single order. A missing RPC result is never evidence of a reorg.
export async function scanBitcoin(rpc, order, { chain, from, payout, depth, now }) {
  const state = Number(order.state);
  if (![State.Waiting, State.Pending, State.Settled].includes(state)) return { wait: 'inactive' };
  if (!Number.isSafeInteger(depth) || depth < 1) throw Error('Invalid confirmation depth');
  const tip = await rpc('getblockchaininfo');
  if (tip.chain !== chain || tip.initialblockdownload !== false ||
      !Number.isSafeInteger(tip.blocks) || tip.blocks < 1) throw Error('Wrong network or unsynced node');
  hash(tip.bestblockhash);
  async function stable(action) {
    const current = await rpc('getblockchaininfo');
    if (current.bestblockhash !== tip.bestblockhash || current.chain !== chain ||
        current.initialblockdownload !== false) throw Error('Bitcoin tip changed, rescan');
    return action;
  }

  const tracked = state !== State.Waiting;
  if (tracked) {
    from = Number(order.height);
    if (tip.blocks < from) return { wait: 'node behind recorded height' };
    const current = hash(await rpc('getblockhash', from));
    if (current !== order.blockHash)
      return stable({ method: 'reportReorg', evidence: order.blockHash });
    if (state === State.Settled) return { wait: 'still canonical' };
    if (BigInt(now) < order.releaseAfter) return { wait: 'delay' };
  }

  if (!Number.isSafeInteger(from) || from < 1) throw Error('Set BTC_FROM to first eligible height');
  if (!tracked && order.toBitcoin && (!payout || !/^0x[0-9a-f]{64}$/.test(payout.txid)
      || !Number.isSafeInteger(payout.vout) || payout.vout < 0 || payout.vout > 0xffffffff))
    throw Error('Use a payout outpoint from the custody journal');
  const expected = tracked ? { txid: order.txid, vout: Number(order.vout) }
    : order.toBitcoin ? payout : undefined;

  let payment;
  for (let h = from; h <= (tracked ? from : tip.blocks); h++) {
    const blockHash = await rpc('getblockhash', h);
    const block = await rpc('getblock', blockHash, 2);
    if (block.height !== h || block.hash !== blockHash || block.confirmations !== tip.blocks - h + 1)
      throw Error('Bitcoin chain changed or inconsistent block');
    if (tracked && hash(block.hash) !== order.blockHash) throw Error('Inclusion changed, rescan');
    for (const match of matches(block, order, expected)) {
      if (payment) throw Error('Ambiguous deposit, reconcile manually');
      payment = match;
    }
  }
  if (!payment) return { wait: 'no exact output' };
  if (payment.confirmations < depth) return { wait: 'confirmations' };
  return stable({ method: tracked ? 'finalize' : 'observe', evidence: payment });
}
