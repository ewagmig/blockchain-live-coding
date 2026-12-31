import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import solc from 'solc';

const require = createRequire(import.meta.url);
export function compile(test = false) {
  const paths = ['contracts/WbtcBridge.sol'];
  if (test) paths.push('test/MockWBTC.sol');
  const sources = Object.fromEntries(paths.map(path =>
    [path, { content: readFileSync(new URL(path, import.meta.url), 'utf8') }]));
  const input = {
    language: 'Solidity', sources,
    settings: {
      optimizer: { enabled: true, runs: 200 },
      evmVersion: 'cancun',
      outputSelection: { '*': { '*': ['abi', 'evm.bytecode.object'] } }
    }
  };
  const result = JSON.parse(solc.compile(JSON.stringify(input), {
    import: path => ({ contents: readFileSync(require.resolve(path), 'utf8') })
  }));
  if (result.errors?.length) throw new Error(result.errors.map(e => e.formattedMessage).join('\n'));
  return Object.assign({}, ...paths.map(path => result.contracts[path]));
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  console.log(JSON.stringify(compile().WbtcBridge, null, 2));
}
