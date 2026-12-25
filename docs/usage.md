# Tokens, cost and budgets

This page explains how to see the tokens and the estimated cost of the
agents. It also tells you how to set prices and how to give a sandbox a
budget.

The gateway of Sandpit already reads the traffic to the model APIs, because
it puts your credentials in the requests. It counts the tokens in the
answers. The agent does not see this, and the answers do not get slower.

## See the usage

```console
$ sandpit usage
SANDBOX        AGENT   REQUESTS  INPUT   OUTPUT  CACHE READ  CACHE WRITE  TOTAL  COST
claude-my-app  claude  212       48.1k   96.3k   14.2M       1.1M         15.4M  subscription
codex-tools    codex   37        210k    18.4k   1.9M        0            2.1M   $1.23
TOTAL          -       249       258.1k  114.7k  16.1M       1.1M         17.6M  $1.23
```

The default is one line for each sandbox and the last 30 days. To change
this, use these options:

| Option | What it does |
| --- | --- |
| `--since` | Sets the start: a time such as `24h` or `7d`, a date such as `2026-01-31`, or `all`. |
| `--by` | Shows one line for each `sandbox`, `agent`, `model` or `day`. |
| `--sandbox` | Counts only one sandbox. Give its name or its ID. |
| `--json` | Writes JSON for scripts. |

For example, this command shows the tokens of one sandbox for each day:

```console
$ sandpit usage --by day --sandbox claude-my-app
```

The columns have these numbers:

- `INPUT` has the tokens that the provider read, without its cache.
- `OUTPUT` has the tokens that the model wrote, with its reasoning.
- `CACHE READ` and `CACHE WRITE` have the tokens that came from the cache
  of the provider and that went to it. Long sessions read the same text
  many times, so `CACHE READ` is often the largest number.
- `TOTAL` is the sum.
- `COST` is an estimate in US dollars. See [Prices](#prices).

Sandpit counts in whole hours. The days are in the time zone of the daemon.
The numbers stay after you remove a sandbox. Sandpit removes them after 400
days.

You can also see the usage in the [terminal dashboard](tui.md). Press `u`
in the Sandboxes tab. Press `u` in the details of a sandbox to see only
that sandbox.

The desktop app has the same numbers on its [Usage](desktop.md#usage)
screen, with a chart of the tokens of each day.

## What Sandpit counts

Sandpit reads the answers of these APIs, as JSON, as a stream and as a
WebSocket:

- the Messages API of Anthropic;
- the Responses API and the Chat Completions API of OpenAI, also from other
  providers that use the same format;
- the Gemini API of Google.

These are the numbers that you get for each agent:

| Agent | Counted |
| --- | --- |
| `claude`, `codex`, `gemini`, `copilot` | Yes |
| `opencode`, `docker-agent`, `goose`, `pi` | Yes, for each model provider with one of the APIs above. Amazon Bedrock has no numbers. |
| `grok` | Yes, with an API key of xAI in Sandpit. |
| `antigravity` | Yes, with an API key of Google in Sandpit. With a Google login, the login stays in the sandbox and Sandpit does not read the traffic. |
| `droid` | Only the answers in the format of one of the APIs above. Sandpit does not know if Factory uses another format. |
| `cursor` | No. Cursor has an API of its own. |
| `kiro` | No. Sandpit counts only the requests. |

Sometimes the numbers are missing. The text below the table of `sandpit
usage` tells you when:

- **Sandpit does not hold the credential.** When you sign in to an agent in
  the sandbox with your own key, the gateway does not decrypt the traffic.
  Give the credential to Sandpit with `sandpit secret set`. See
  [Credentials](credentials.md).
- **The provider gives no numbers that Sandpit can read.** These are Amazon
  Bedrock, Kiro and Cursor.
- **An answer did not end.** When the agent or an error stops an answer, the
  last numbers are missing. An agent can also ask an API for no numbers. The
  real use is then higher.

## Prices

The cost is an estimate and not an invoice. Look at the page of the
provider for the real cost.

- **An API key** has a cost when Sandpit knows the price of the model.
- **A subscription** has tokens and no cost. The column shows
  `subscription`.
- **A model with no price** shows `no price`, or `+ ?` after the cost of the
  other models.

Sandpit has no built-in prices: you give the prices of your models in
`settings.yaml`, in US dollars for one million tokens:

```yaml
usage:
  prices:
    example-large*:
      input: 4
      output: 20
      cache_read: 0.4
      cache_write: 5
    example-small:
      input: 0.5
      output: 2
```

1. Run `sandpit usage --by model` to see the names of the models.
2. Add the prices from the page of the provider.
3. Tell the daemon to read the file again. See
   [Change the settings](configuration.md#the-settings-file).

A name with `*` at the end is the start of a name. The longest name that
matches wins. With no `cache_read` or `cache_write`, the price of `input`
applies. `cache_write_1h` is the price for a cache time of one hour.

A new price also applies to old numbers, because Sandpit keeps only the
tokens. Sandpit does not know the prices for a long context, for batches,
for a fast mode or for your contract.

## Budgets

A budget is a limit for the tokens or for the estimated cost of a sandbox:

```console
$ sandpit usage budget claude-my-app --tokens 20M --period day --action block
SANDBOX        TOKENS       COST               PERIOD  ACTION  FROM     STATE
claude-my-app  3.2M of 20M  $0.00 of no limit  day     block   sandbox  ok
The budget starts again at 2026-12-26 00:00.
```

| Option | What it does |
| --- | --- |
| `--tokens` | Sets the largest number of tokens, for example `500k` or `20M`. The tokens of the cache count too. |
| `--cost` | Sets the largest estimated cost in US dollars. |
| `--period` | Sets when the budget starts again: `day`, `month` or `total` (never). The default is `total`. |
| `--action` | Sets what happens after the budget: `alert` or `block`. The default is `alert`. |
| `--none` | Gives the sandbox no budget, also when the settings have one. |
| `--reset` | Uses the budget of the settings again. |

With no option, the command shows the budget and its use. In the desktop
app, go to **Usage** and select **Set a budget** beside the sandbox.

Sandpit sends an alert when the sandbox used 80% and 100% of its budget.
With `block`, the gateway then refuses more requests to the model APIs.
The agent shows the reason and the command that changes the budget. Other
connections of the sandbox still work.

To give each sandbox a budget, use `settings.yaml`:

```yaml
usage:
  budget:
    tokens: 50M
    period: day
    action: block
```

A budget has these limits:

- An answer that already started goes on. The use can go over the budget by
  the answers that run at that time.
- Sandpit cannot count the traffic that it does not read, and it does not
  block it. See [What Sandpit counts](#what-sandpit-counts).
- A cost budget counts only requests with an API key and a known price.
  Sandpit sends an alert when a sandbox uses a model with no price. For a
  subscription, use `--tokens`.

## Privacy

Sandpit stores only numbers, times and names: the sandbox, the agent, the
provider and the model. It never stores the text of a request or an answer.
The files are in `<data>/usage/`, only your user can read them, and Sandpit
sends them to nobody.

To remove the numbers, stop the daemon, remove the folder and start the
daemon. This also removes the budgets of the sandboxes.
