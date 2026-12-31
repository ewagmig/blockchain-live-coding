import { createVM } from '@ethereumjs/vm';
import { createBlock } from '@ethereumjs/block';
import { createAddressFromString, bytesToHex, hexToBytes } from '@ethereumjs/util';
import { getAddress, Interface, keccak256, toBeHex } from 'ethers';
import { compile } from '../compile.mjs';
import { prepare, submit, verifyCallback } from '../scan.mjs';

const artifacts = compile(true);
export const abi = artifacts.WbtcBridge.abi;
export const oracle = '0x' + '11'.repeat(20);
export const user = '0x' + '22'.repeat(20);
export const script = '0x0014' + '33'.repeat(20);
export const amount = 10_000_001n;
export const blockId = n => toBeHex(n, 32);
export const txid = blockId(789);
export const proof = {
  txid, vout: 1, blockHash: blockId(100), height: 100, confirmations: 6,
  sats: amount, scriptHash: keccak256(script)
};

// A controllable Bitcoin Core RPC double. Changing fork replaces the active hashes.
export function bitcoin() {
  const chain = { tip: 105, fork: 0, include: true, value: '0.10000001', script, txid };
  const hash = n => blockId(n + chain.fork * 1000).slice(2);
  chain.rpc = async (method, key, verbosity) => {
    if (method === 'getblockchaininfo') return {
      chain: 'regtest', initialblockdownload: false, blocks: chain.tip, bestblockhash: hash(chain.tip)
    };
    if (method === 'getblockhash') return hash(key);
    if (method !== 'getblock' || verbosity !== 2) throw Error('Unexpected Bitcoin RPC');
    const height = Number('0x' + key) - chain.fork * 1000;
    const output = { n: 1, value: chain.value, scriptPubKey: { hex: chain.script.slice(2) } };
    const tx = { txid: chain.txid.slice(2), vin: [{}], vout: [
      { n: 0, value: '0.20000000', scriptPubKey: { hex: '51' } }, output
    ] };
    if (chain.duplicate) tx.vout.push({ ...output, n: 2 });
    if (chain.coinbase) tx.vin[0].coinbase = '01';
    return { hash: key, height, confirmations: chain.tip - height + 1,
      tx: chain.include && height === 100 ? [tx] : [] };
  };
  return chain;
}

export async function fixture() {
  const vm = await createVM();
  const btc = bitcoin();
  const ctx = { now: 1000n, finalized: 20, ethHash: blockId(500), btc, vm };
  const receipts = new Map();
  const addr = createAddressFromString;
  async function execute(from, to, data, simulate = false) {
    if (simulate) await vm.evm.journal.checkpoint();
    try {
      const block = createBlock({ header: { timestamp: ctx.now } }, { common: vm.common });
      const result = await vm.evm.runCall({
        caller: addr(from), to: to && addr(to), data: hexToBytes(data), block, gasLimit: 10000000n
      });
      const output = bytesToHex(result.execResult.returnValue);
      if (result.execResult.exceptionError) {
        const reason = new Interface([]).parseError(output);
        throw Error(reason?.args[0] ?? 'EVM reverted');
      }
      const logs = (result.execResult.logs ?? []).map(([address, topics, data]) => ({
        address: bytesToHex(address), topics: topics.map(t => bytesToHex(t)), data: bytesToHex(data)
      }));
      return { output, logs, created: result.createdAddress?.toString() };
    } finally {
      if (simulate) await vm.evm.journal.revert();
    }
  }
  async function deploy(artifact, args) {
    const iface = new Interface(artifact.abi);
    const bytecode = '0x' + artifact.evm.bytecode.object + iface.encodeDeploy(args).slice(2);
    const address = getAddress((await execute(oracle, undefined, bytecode)).created);
    const call = async (method, args = [], from = oracle) => {
      const data = iface.encodeFunctionData(method, args);
      const result = await execute(from, address, data, iface.getFunction(method).constant);
      const decoded = iface.decodeFunctionResult(method, result.output);
      return decoded.length ? decoded[0] : undefined;
    };
    return { address, call };
  }
  const token = await deploy(artifacts.MockWBTC, []);
  const bridge = await deploy(artifacts.WbtcBridge, [token.address, oracle, 6, 60]);
  await token.call('transfer', [bridge.address, 2n * amount]);
  await token.call('transfer', [user, 2n * amount]);
  await token.call('approve', [bridge.address, 2n * amount], user);
  const eth = async (method, arg) => {
    if (method === 'eth_chainId') return '0x7a69';
    if (method === 'eth_getBlockByNumber') return {
      number: arg === 'finalized' ? toBeHex(ctx.finalized) : arg,
      hash: ctx.ethHash, timestamp: toBeHex(ctx.now)
    };
    if (method === 'eth_call') return (await execute(arg.from ?? user, arg.to, arg.data, true)).output;
    if (method === 'eth_getTransactionReceipt') return receipts.get(arg);
    throw Error('Unexpected Ethereum RPC');
  };
  const signer = {
    getAddress: async () => oracle,
    provider: { getNetwork: async () => ({ chainId: 31337n }) },
    async sendTransaction({ to, data }) {
      const hash = blockId(1000 + receipts.size);
      const { logs } = await execute(oracle, to, data);
      receipts.set(hash, { status: '0x1', blockNumber: '0x14', blockHash: ctx.ethHash, logs });
      return { hash };
    }
  };
  const plan = (extra = {}) => prepare({
    eth, btc: btc.rpc, abi, bridge: bridge.address, id: 1n, chain: 'regtest', from: 100, ...extra
  });
  return Object.assign(ctx, {
    eth, receipts, signer, plan, address: bridge.address, token: token.call, call: bridge.call,
    deposit: () => bridge.call('openDeposit', [user, amount, script]),
    withdraw: () => bridge.call('requestWithdrawal', [amount, script], user),
    balance: (who = user) => token.call('balanceOf', [who]),
    order: (id = 1) => bridge.call('getOrder', [id]),
    async relay(extra) {
      const action = await plan(extra);
      if (action.wait) throw Error(action.wait);
      const hash = await submit(action, signer);
      if (!await verifyCallback(eth, abi, action, hash)) throw Error('Not final');
      return action.method;
    }
  });
}
