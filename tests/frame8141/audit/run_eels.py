"""Replay the pinned EELS suite in two independent Go modules (see EELS.md)."""
import collections
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

BSC = Path(__file__).resolve().parents[3]
GETH = "7ef6550909252655cb12c437712302d7884c2861"
ARCHIVE = "481361a8c4e6accde005a3bf47bd14576a31c9dc331aa5d7bc9533c41a6e1f39"
EXPECTED = "d7b9043928439668845aca943edd3cff585b50eea2a69d29d3f44c8cbdc3cd68"
PROFILES = ("Bogota", "PtolemyII", "PtolemyIIAmsterdam")
# All EIP-8141 state and transaction fixtures, plus the two complete files
# that cover 7851 migration and the disabled signer's interaction with 8151.
SUITES = {
    "tests/bogota/eip8141_frame_transactions/": 1873,
    "tests/bogota/eip7851_code_controlled_delegation/test_migration.py::": 12,
    "tests/bogota/eip8151_account_code_restricted_ecrecover/test_code_controlled_delegation.py::": 6,
}


def check(ok, message):
    if not ok:
        raise SystemExit(message)


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def fixtures(archive):
    check(digest(archive) == ARCHIVE, "wrong fixture archive")
    entries = {}
    # No extraction onto the host. The digest covers the index and files.
    with tarfile.open(archive, "r|gz") as tar:
        for member in tar:
            if not member.name.startswith(("fixtures/state_tests/", "fixtures/transaction_tests/")):
                continue
            if not member.name.endswith(".json") or "/bogota/eip" not in member.name:
                continue
            for name, body in json.load(tar.extractfile(member)).items():
                if name.startswith(tuple(SUITES)):
                    check(name not in entries, f"duplicate {name}")
                    entries[name] = body
    for suite, size in SUITES.items():
        check(sum(i.startswith(suite) for i in entries) == size, f"wrong count for {suite}")
    return entries


def project(name, body):
    if "result" in body:
        return {"ID": name, "TxBytes": body["txbytes"]}
    post, = body["post"]["Bogota"]
    return {"ID": name, "TxBytes": post["txbytes"], "Env": body["env"], "Pre": body["pre"]}


def replay(repo, profiles, temp):
    # Geth and BSC have the same module path. The overlay compiles the same
    # runner in each checkout, with a tiny adapter for Geth's static checks.
    source = (BSC / "tests/frame_eels_test.go").read_text()
    if profiles == PROFILES[:1]:
        source += """
func frameFixtureIntrinsic(tx *types.Transaction, rules params.Rules) (uint64,error) {
    if err:=tx.FrameTxValidateStatic();err!=nil{return 0,err}
    return types.FrameTxIntrinsicGas(tx.Frames(),*tx.FrameSender())
}
"""
    probe = temp / "test.go"
    probe.write_text(source)
    overlay = temp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(repo / "tests/frame_eels_test.go"): str(probe)}}))
    env = dict(os.environ, FRAME_EELS_INPUT=str(temp / "input.json"))
    if profiles == PROFILES[:1] and "GETH_GOMODCACHE" in env:
        env["GOMODCACHE"] = env["GETH_GOMODCACHE"]
    output = subprocess.check_output(
        ["go", "test", "-mod=readonly", "-count=1", "-v", "-overlay", str(overlay),
         "-run", "^TestFrameEELS$", "./tests"], cwd=repo, text=True,
        env=env)
    results = collections.defaultdict(dict)
    for line in output.splitlines():
        if line.startswith("EELS "):
            _, i, profile, data = line.split(" ", 3)
            check(profile in profiles and profile not in results[int(i)], line)
            results[int(i)][profile] = json.loads(data)
    check(len(results) == sum(SUITES.values()), f"wrong result count in {repo}")
    return results


def validate_eth(name, body, eth):
    tx = "result" in body
    expected = body["result"]["Bogota"] if tx else body["post"]["Bogota"][0]
    exception = expected.get("exception" if tx else "expectException")
    check(bool(exception) == bool(eth.get("Error")), f"ETH acceptance mismatch {name}")
    if exception:
        return exception
    if tx:
        check(eth["Hash"] == expected["hash"] and eth["Sender"].lower() == expected["sender"]
              and eth["Gas"] == int(expected["intrinsicGas"], 16), f"ETH tx mismatch {name}")
    else:
        receipt = expected["receipt"]
        check(eth["Hash"] == receipt["transactionHash"] and eth["Receipt"] == receipt["rlp"]
              and eth["Gas"] == int(receipt["cumulativeGasUsed"], 16)
              and eth["Root"] == expected["hash"] and eth["Logs"] == expected["logs"],
              f"ETH state mismatch {name}")
    return "valid"


def reason(name, profile, got, eth, body):
    check(got["EIP8151"] == (profile == "Bogota"), f"unexpected ECRECOVER {name}")
    for key in ("Hash", "SigHash", "Sender"):
        check(got.get(key) == eth.get(key), f"{key} diverged {name}")
    if got == dict(eth, EIP8151=got["EIP8151"]):
        return "same"
    err = got.get("Error", "")
    if err == "blob hashes not supported in BSC frame transactions":
        return "BSC blob restriction"
    if (got.get("Receipt") and got["Receipt"] == eth.get("Receipt")
            and got["Logs"] == eth["Logs"] and got["Root"] != eth["Root"]):
        # Existing 0x03 controls charge one wei per blob gas unit.
        blobs = len(body["transaction"].get("blobVersionedHashes", []))
        expected = int(eth["Coinbase"]) + blobs * 131072
        check(got["Coinbase"] == "0" and got["System"] == str(expected), f"unexpected fee recipient {name}")
        return "Parlia fees"
    if profile == "PtolemyII":
        if err == "invalid frame tx format: state gas before Amsterdam":
            return "state gas disabled"
        if err == "transaction gas limit too high (cap: 16777216, tx: 120000000)":
            return "legacy transaction cap"
        if (not err and got["Gas"] != eth.get("Gas")) or err.startswith("max fee per gas less than block base fee:"):
            return "pre-Amsterdam accounting"
    if err and eth.get("Error") == err + ", blobBaseFee: 1":
        return "no frame blob base fee"
    if err == "invalid frame execution: proof frame claim does not hold" and "coinbase-exact]" in name:
        return "Pasteur coinbase restriction"
    if "eip8151_" in name or ("test_proof_frames.py" in name and not err and eth.get("Error")):
        return "EIP-8151 disabled"
    raise SystemExit(f"unknown divergence {profile} {name}: {got}")


def main():
    if len(sys.argv) != 4:
        raise SystemExit("usage: run_eels.py ARCHIVE GETH_DIR OUTPUT.jsonl")
    archive, geth, out = [Path(p).resolve() for p in sys.argv[1:]]
    check(not out.exists(), f"output file already exists: {out}")
    entries = fixtures(archive)
    vectors = [project(i, entries[i]) for i in sorted(entries)]
    with tempfile.TemporaryDirectory() as d:
        temp = Path(d).resolve()
        (temp / "input.json").write_text(json.dumps(vectors))
        # Archive exactly the pinned commit without checking out another branch.
        eth = temp / "geth"
        eth.mkdir()
        with subprocess.Popen(["git", "archive", GETH], cwd=geth, stdout=subprocess.PIPE) as source:
            subprocess.run(["tar", "-xf", "-"], cwd=eth, stdin=source.stdout, check=True)
            check(source.wait() == 0, "failed to read pinned Geth commit")
        a = replay(eth, PROFILES[:1], temp)
        b = replay(BSC, PROFILES[1:], temp)
    counts = collections.Counter()
    with out.open("x") as target:
        sample = {v["ID"]: v for v in json.loads((BSC / "tests/frame8141/testdata/hegota.json").read_text())}
        check(len(sample) == 14, "incorrect offline sample size")
        for i, vector in enumerate(vectors):
            name = vector["ID"]
            check(set(a[i]) == {"Bogota"} and set(b[i]) == set(PROFILES[1:]), f"missing profile {name}")
            if name in sample:
                check(sample.pop(name) == dict(vector, Expected={**a[i], **b[i]}), f"offline sample drift {name}")
            eth = a[i]["Bogota"]
            original = validate_eth(name, entries[name], eth)
            row = {"id": name, "fixture": entries[name]["_info"]["hash"], "original": original}
            for profile, got in {**a[i], **b[i]}.items():
                why = reason(name, profile, got, eth, entries[name])
                row[profile] = dict(got, reason=why)
                counts[(profile, why)] += 1
            print(json.dumps(row, sort_keys=True, separators=(",", ":")), file=target)
    check(not sample, "unmatched offline sample IDs")
    for (profile, label), count in sorted(counts.items()):
        print(profile, label, count)
    actual = digest(out)
    print("SHA256", actual)
    check(actual == EXPECTED, "unexpected per-ID results, inspect the report")


if __name__ == "__main__":
    main()
