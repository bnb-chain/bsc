// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

import { spawnSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";

const source = "QuietModeController.sol";
const argv = process.argv.slice(2);
const check = argv[0] === "--check";
if (check) argv.shift();
const [command = "solc", ...args] = argv;

function run(flag, input) {
    const result = spawnSync(command, [...args, flag], { encoding: "utf8", input });
    if (result.error) throw result.error;
    if (result.status !== 0) throw new Error(result.stderr || result.stdout);
    return result.stdout;
}

if (!run("--version").includes("0.8.17+commit.8df45f5f")) {
    throw new Error("Quiet Mode bytecode requires solc 0.8.17+commit.8df45f5f");
}

const input = JSON.stringify({
    language: "Solidity",
    sources: { [source]: { content: readFileSync(new URL(source, import.meta.url), "utf8") } },
    settings: {
        optimizer: { enabled: true, runs: 200 },
        metadata: { bytecodeHash: "none" },
        outputSelection: {
            [source]: {
                QuietModeController: ["evm.deployedBytecode.object"],
            },
        },
    },
});
const output = run("--standard-json", input);
const result = JSON.parse(output.slice(output.indexOf("{")));
for (const diagnostic of result.errors ?? []) {
    if (diagnostic.severity === "error") throw new Error(diagnostic.formattedMessage);
}

const file = new URL("QuietModeController", import.meta.url);
const runtime = result.contracts[source].QuietModeController.evm.deployedBytecode.object + "\n";
if (check) {
    if (readFileSync(file, "utf8") !== runtime) throw new Error("Embedded QuietModeController is out of date");
} else {
    writeFileSync(file, runtime);
}
