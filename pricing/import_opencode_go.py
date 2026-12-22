"""Rebuild providers/opencode-go.json from OpenCode Go's public models endpoint.

Run from the repository root, review the diff, then regenerate index.json with
`go run ./pricing/cmd/catalog`. Unknown price structures stop the import rather
than being guessed.
"""
import json
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

ENDPOINT = "https://opencode.ai/inference/go/v1/models"
SOURCE = "https://opencode.ai/console/go#pricing"


def only(value, allowed, where):
    if unknown := set(value) - set(allowed):
        raise SystemExit(f"{where}: unknown fields {sorted(unknown)}")


def number(value):
    value = round(value, 9)
    return int(value) if value == int(value) else value


def cache_write(cache):
    """The shortest lifetime is what a request gets without asking for more."""
    write = cache.get("write", 0)
    if isinstance(write, dict):
        write = write["5m"] if "5m" in write else write["30m"]
    return write


def prices(inp, out):
    cache = inp.get("cache", {})
    only(cache, ["read", "write"], "cache")
    return {"input": inp["price"], "output": out["price"], "cache_read": cache.get("read", 0), "cache_write": cache_write(cache)}


def context_rule(inp, out, where):
    ins, outs = inp.get("overrides", []), out.get("overrides", [])
    if not ins and not outs:
        return []
    if len(ins) != 1 or len(outs) > 1:
        raise SystemExit(f"{where}: unsupported context overrides")
    over = ins[0]["when"]["context"]["gt"]
    if ins[0]["when"] != {"context": {"gt": over}} or (outs and outs[0]["when"] != ins[0]["when"]):
        raise SystemExit(f"{where}: unsupported override condition")
    return [{"input_tokens_over": over, **prices(ins[0], outs[0] if outs else out)}]


def peak_rule(multipliers, base, where):
    if not multipliers:
        return []
    if len(multipliers) != 1:
        raise SystemExit(f"{where}: unsupported multipliers")
    when, factor = multipliers[0]["when"], multipliers[0]["factor"]
    only(when, ["utc_days", "any"], where)
    windows = []
    for window in when["any"]:
        start, end = window["all"]
        windows.append(f"{start['utc_hours']['gte']}-{end['utc_hours']['lt']}")
    return [{"days": when["utc_days"]["in"], "utc": windows, **{k: number(v * factor) for k, v in base.items()}}]


request = urllib.request.Request(ENDPOINT, headers={"User-Agent": "at-pricing"})
with urllib.request.urlopen(request, timeout=30) as response:
    listed = json.load(response)["data"]
today = datetime.now(timezone.utc).date().isoformat()
models = []
for item in listed:
    name, cost = item["id"], item["cost"]
    only(cost, ["text", "audio", "multipliers"], name)
    inp, out = cost["text"]["input"], cost["text"]["output"]
    only(inp, ["price", "cache", "overrides"], name)
    only(out, ["price", "overrides"], name)
    base = prices(inp, out)
    context, peak = context_rule(inp, out, name), peak_rule(cost.get("multipliers"), base, name)
    if context and peak:
        raise SystemExit(f"{name}: context and peak rates together are not supported")
    notes = "OpenCode Go rate per the models endpoint; usage counts toward the plan's allowance, so this is not an invoice amount."
    if base["cache_write"] == 0:
        notes += " No separate cache-write price is listed."
    if context:
        notes += " The rule prices the whole request above the context threshold."
    if peak:
        notes += " Base is the off-peak rate; the rule is the peak rate. OpenCode lists no holiday exception."
    entry = {"model": name, "source_url": SOURCE, "verified_at": today, "notes": notes, **base}
    if rules := context + peak:
        entry["rules"] = rules
    models.append(entry)

body = ",\n".join("    " + json.dumps(m, ensure_ascii=False, separators=(",", ":")) for m in models)
path = Path(__file__).resolve().parent / "providers" / "opencode-go.json"
path.write_text('{\n  "provider": "opencode-go",\n  "models": [\n' + body + "\n  ]\n}\n")
print(f"Wrote {len(models)} models to {path.name}")
