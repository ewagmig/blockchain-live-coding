import assert from 'node:assert/strict';
import test from 'node:test';
import { amount, fixture, txid } from './fixture.mjs';

test('BTC deposit waits for six confirmations and the release delay', async () => {
  const bridge = await fixture();
  const before = await bridge.balance();
  await bridge.deposit();
  bridge.btc.tip = 104; // Payment at height 100 has only five confirmations.
  assert.equal((await bridge.plan()).wait, 'confirmations');
  bridge.btc.tip++;
  assert.equal(await bridge.relay(), 'observe');
  assert.equal((await bridge.plan()).wait, 'delay');
  assert.equal(await bridge.balance(), before);
  assert.equal(await bridge.call('reserved'), amount);
});

for (const { direction, debt, delta, payout } of [
  { direction: 'BTC → WBTC', debt: 'missingDeposits', delta: amount },
  { direction: 'WBTC → BTC', debt: 'unpaidBtc', delta: -amount, payout: { txid, vout: 1 } }
]) {
  test(`${direction} pauses on reorg and repairs without settling WBTC twice`, async () => {
    const bridge = await fixture();
    const before = await bridge.balance();
    const pool = await bridge.balance(bridge.address);
    if (payout) {
      const id = await bridge.withdraw();
      await bridge.call('acceptWithdrawal', [id]);
    } else {
      await bridge.deposit();
    }

    async function settle() {
      assert.equal(await bridge.relay({ payout }), 'observe');
      bridge.now = (await bridge.order()).releaseAfter;
      assert.equal(await bridge.relay({ payout }), 'finalize');
      assert.equal(await bridge.call('reserved'), 0n);
      assert.equal(await bridge.call(debt), 0n);
      assert.equal(await bridge.call('paused'), false);
      assert.equal(await bridge.balance(), before + delta);
      assert.equal(await bridge.balance(bridge.address), pool - delta);
    }

    await settle();
    bridge.btc.fork++;
    bridge.btc.include = false;
    assert.equal(await bridge.relay({ payout }), 'reportReorg');
    assert.equal(await bridge.call('paused'), true);
    assert.equal(await bridge.call(debt), amount);
    assert.equal((await bridge.plan({ payout })).wait, 'no exact output');

    bridge.btc.include = true;
    await settle();
  });
}
