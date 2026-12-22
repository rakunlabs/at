# AT Pricing

Reviewed provider prices maintained alongside AT. Edit `providers/<provider>.json`;
`index.json` is the generated public catalog consumed by **Model Pricing → AT Pricing**:

https://raw.githubusercontent.com/rakunlabs/at/main/pricing/index.json

## Update prices

1. Check the provider's **official** pricing and model documentation.
2. Edit or add a provider file. Every model needs a source URL, verification date
   (`YYYY-MM-DD`) and notes describing the rate's scope.
3. From the repository root, run:

   ```sh
   go run ./pricing/cmd/catalog
   go test ./pricing/...
   ```

4. Include both the provider file and generated `index.json` in the PR.
   CI checks the schema, duplicate IDs/aliases, prices and generated-index freshness.
5. Once merged into `main`, deployed AT instances can fetch the new catalog without
   a server rebuild. A local change alone does not publish it to GitHub.

## Contract (v1)

- Currency: **USD**. All four prices are **per 1 million tokens**.
- `input`, `output`, `cache_read`, `cache_write` are explicit numbers or `null`.
  `null` means unknown; such entries are **not offered for sync**, because the
  effective-price database only supports numbers. Never invent a zero for missing data.
- `0` means no charge in that billing bucket (including an unsupported operation
  or writes already billed as ordinary input). Explain this in `notes`.
- Aliases must be verified API identifiers for the **same rate**. They map back
  to the canonical model, so saved mappings survive an alias change.
- Providers name the **billing vendor**, not the adapter protocol. An
  OpenAI-compatible connection can use a unique exact model/alias match from
  another vendor. Cloud adapters are not automatically assigned direct API rates.
  Azure/Bedrock/Vertex pricing should have their own verified provider files.
- Standard global, synchronous text-token rates are the default scope. These
  are API list prices, not subscription bills. Media, tool calls, taxes, discounts,
  batch/fast modes and residency uplifts are not included unless explicitly noted.

### OpenCode Go

`providers/opencode-go.json` is generated: run `python3 pricing/import_opencode_go.py`
(OpenCode's public models endpoint), review the diff and rebuild the index. The
rates match only providers whose base URL is OpenCode's Go endpoint; its
pay-as-you-go endpoint has different prices and is not covered.

### Conditional rates

A model whose price depends on the request carries `rules` next to its base
prices. The first rule whose conditions all hold prices the **whole request**:

```json
{"model": "claude-haiku-5-5", "input": 0.1, "output": 0.5, "cache_read": 0.01, "cache_write": 0.125,
 "rules": [{"input_tokens_over": 100000, "input": 0.5, "output": 2.5, "cache_read": 0.05, "cache_write": 0.625}]}
```

- `input_tokens_over`: more input tokens than this, cache reads and writes
  included. For "200K and above" write `199999`.
- `days` (`mon` … `sun`) and `utc` (`HH:MM-HH:MM`, end exclusive, within one
  day): when the request **started**, in UTC.
- `except_dates`: UTC dates on which a scheduled rule does not apply.
- All four prices are required.

DeepSeek's peak rate skips Chinese public holidays. `except_dates` follows the
State Council calendar and must be extended every year;
`TestHolidayListsAreCurrent` fails from December of the last covered year on.
Prices with a schedule are matched automatically only for the vendor's own API
host, because a reseller does not necessarily apply the vendor's peak hours.

The former fixed profiles (`grok-4.6@short`, `deepseek-flash@peak`, …) are gone;
saved mappings to them move to the model with rules on the next sync. AT
versions without rule support reject this catalog and keep using their bundled
copy. `manual_only: true` still marks entries that are never matched
automatically.

Anthropic's default entries use 5-minute cache writes. A 1-hour cache configuration
needs a separate manually selected profile or a manual price override.

## Sync behavior

The server fetches and validates the entire index with a bounded request before
building a preview. Apply fetches again, uses authoritative catalog rates and keeps
manual overrides unless explicitly overwritten. Unknown, invalid or unavailable
catalogs never silently fall back to zero prices or replace database records.
`llm-prices` remains selectable for older saved mappings.

Initial coverage: OpenAI, Anthropic, Google Gemini (Developer API and Vertex AI),
MiniMax, DeepSeek, xAI, OpenCode Go and a small verified Cohere subset. This is a curated
catalog, not an assertion of complete provider coverage.

AT first checks the published catalog so prices can be refreshed without a new
release. If that request or validation fails, it uses the copy of `index.json`
embedded in the binary. Offline installations therefore retain the prices that
were current when their AT binary was built.

`schema.json` describes editable provider files. The Go validator is also used
by the remote reader; the CI schema check enforces required keys and JSON types.
