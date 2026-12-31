# OpenIris
open-source replacement for [Iris | Чат-менеджер](https://t.me/@iris_cm_bot)

## using
- [telego](https://github.com/mymmrac/telego)
- [kdl](https://kdl.dev) with [kdl-go](https://github.com/sblinch/kdl-go) 
- golang
- [llama.cpp](https://github.com/ggml-org/llama.cpp) (local text) and [Ollama](https://ollama.com/) (vision)

## Iris compatibility

Partial command compatibility and remaining work: [docs/iris-compatibility.md](docs/iris-compatibility.md).
Not all features from the original Iris command reference are implemented.

## Quote stickers

Reply with `/q` to create a locally rendered WebP quote sticker; `/q p` sends PNG,
`/q i` sends a PNG file, `/q 3` uses recent messages from the same topic.
Colors, reply context and per-chat personal anonymization: `/q help` or
[docs/quotes.md](docs/quotes.md). No external quote-api, Node.js or MongoDB required.

## Local chat by mention or reply

Text runs locally on **Gemma 4 E2B DECKARD HERETIC UNCENSORED Thinking**
([DavidAU](https://huggingface.co/DavidAU/gemma-4-E2B-it-The-DECKARD-HERETIC-UNCENSORED-Thinking),
[mradermacher Q4_K_M](https://huggingface.co/mradermacher/gemma-4-E2B-it-The-DECKARD-HERETIC-UNCENSORED-Thinking-GGUF/tree/00d8b86fe75afcbc3031f14eda4a8b75c13d285b)).
No cloud model or API key is needed. Internet search **does** contact third parties.
In the configured Telegram group (`allowed-chat-id`), start a message with the
bot's username, e.g. `@your_bot привет`, or reply to a **chat answer** in the
same topic. Iris remembers only the last 1024 answer-part IDs for up to 24 hours
in RAM. After restart or expiry, use the mention again. Replies to the bridge,
commands, errors and queue notices don't start a conversation. Commands such
as `/q` still work on replies. The bot must receive group messages
(admin rights or group privacy disabled via BotFather). It replies in the same topic.

Iris uses informal Russian, jokes about Linux and takes requests for help
seriously. Addressed `zov` gets a fixed local response regardless of case.
Unaddressed insults no longer trigger replies. Leading `@your_bot бан 42`
does not execute a command or start chat. The model
sees the current prompt and, for vision, its attached image. Search summaries
also use the returned snippets. No conversation history, sender details or
replied-to message are passed to either model. Existing group
moderation and quote cache still apply. Private Telegram operations remain
membership-gated; there is no private AI chat.

In the configured XMPP room, use `Ирис, привет`, `nick: py print(6 * 7)` or
`@nick найди Linux` with the configured bot nickname. Text tools work in both
networks; images and uploaded scripts are Telegram-only. Chat questions and
answers are not bridged. XMPP history, self-echoes and OMEMO messages are
ignored: the bot cannot send a confidential group reply. Disconnecting cancels
pending XMPP chat jobs. A verified JID link shares the Telegram request limit;
a nickname alone cannot grant rank. XMPP accepts at most 16 outstanding jobs.

Text uses two CPU threads, 2048 context tokens per slot, up to 384 output tokens
and temperature 0.1. Explicit banter such as `пошути про Linux` uses 0.75,
128 output tokens and no tools. Incomplete tool plans are never executed. Long answers
are split for Telegram. Processing has a three-minute deadline after queueing.
Each participant can have one pending or active request.
Two generations can run concurrently; additional users receive
a queue acknowledgement and their requests wait for a free worker. Python/OCR
and search have separate worker pools. The text model sleeps after five idle
minutes; waking it up may take time. Use `-дк ии` to disable chat or `+дк ии`
to enable it.

### Text server (Alpine / OpenRC)

Tested with `llama-server-1.1.0-r0`. Do not import this GGUF into Ollama
0.17.7: it lacks Gemma 4 support. The GGUF's embedded template forces thinking
on. [gemma.openrc](gemma.openrc) supplies a text-only template that omits the
thinking token. The service binds only to `127.0.0.1:8082`. Check CPU numbering
first and override `gemma_cpu=5,7` in `/etc/conf.d/gemma` as needed.

```sh
# From the repository root. Create the user and group only once.
doas apk add llama-server curl util-linux
doas addgroup -S irisgemma
doas adduser -S -D -H -G irisgemma -h /var/lib/openiris-gemma -s /sbin/nologin irisgemma
doas install -d -m 0750 -o root -g irisgemma /var/lib/openiris-gemma
name=gemma-4-E2B-it-The-DECKARD-HERETIC-UNCENSORED-Thinking
rev=00d8b86fe75afcbc3031f14eda4a8b75c13d285b
file=$(mktemp) || exit 1
trap 'rm -f "$file"' EXIT
curl -fL "https://huggingface.co/mradermacher/$name-GGUF/resolve/$rev/$name.Q4_K_M.gguf" -o "$file" || exit 1
echo "652dca981a9b2276432cf54abfbe40a4923ae0a1a2d3d1406c5c0341e37f7eff  $file" | sha256sum -c - || exit 1
doas install -m 0640 -g irisgemma "$file" /var/lib/openiris-gemma/gemma.gguf
doas install -m 0755 gemma.openrc /etc/init.d/gemma
doas rc-service gemma start
curl -fsS --retry-all-errors --retry 40 --retry-delay 3 http://127.0.0.1:8082/health
```

Before switching, test real questions, memory use and latency with vision on
the target host. The GGUF alone is 3.43 GB. Keep the previous bot executable
until startup and smoke tests pass; to roll back, restore it, restart OpenIris,
stop `gemma` and remove that service from the default runlevel. Do not remove
the previous Ollama model. After verification: `doas rc-update add gemma default`.

### Vision server

On Alpine with OpenRC, the optional `ollama.openrc` service runs Ollama as
the `ollama` system user, binds to loopback, disables cloud features and pins
the process and its children to the selected CPUs with nice level 15. It needs
`/usr/bin/taskset`, `nproc` and `/usr/bin/ollama`. Install the script as
`/etc/init.d/ollama` (mode 0755). The default is the last logical CPU. To use
two cores, set e.g. `ollama_cpu=5,7` in `/etc/conf.d/ollama` after checking
which logical CPUs belong to different cores on your machine.
Start the service before pulling the model; enable it with `rc-update add ollama default`.
On Alpine 3.25 with `ollama-0.17.7-r1`, check `ldd /usr/lib/ollama/libggml-cpu-haswell.so`
if inference is unusually slow. If the package is missing `libggml-base.so.0`
and `readelf -d /usr/lib/ollama/libggml-base.so` confirms that exact SONAME,
restore the missing link with `doas ln -s libggml-base.so /usr/lib/ollama/libggml-base.so.0`
and restart Ollama. This lets the runner load the optimized CPU backend.

To test the text model, WASI and web results without contacting Telegram, run
`OPENIRIS_TEST_GEMMA=1 go test ./internal/openiris -run '^TestMentionLive(Gemma|Parallel)$' -parallel 2 -timeout 22m -count=1 -v`.

### Chat tools

Use the leading mention or reply to Iris. Gemma can answer directly, write a
Python calculation (`Сколько будет 12345 × 6789?`) or request a web search
(`Какая сейчас версия ядра Linux?`). Asking `Укажи источник` requests search.
Only one validated action is allowed. No tools are dispatched from images,
Python output, Telegram blockquotes or search results. The bot quotes the
script it ran or the actual result titles and links below its answer.

Automatic searches send up to six terms from the question to Mwmbl and Russian
Wikipedia. Iris rejects requests for credentials locally and checks for configured
secrets and recognizable token patterns before chat, relay and search. This
does not reliably detect arbitrary secrets, especially inside images or files.
Never include private information. Say `без интернета` or `без запуска` in
an ordinary question for a text-only reply. Search uses snippets, not full pages;
they may be irrelevant or stale. A link is not proof the claim is correct.
Results must share a subject term with the query. Common gambling promotions
are filtered before summarization and citation. These checks are heuristic.
If Iris cannot confirm the answer, it omits citations. If summarization fails,
Iris can return the filtered snippets themselves.

- `@your_bot найди в интернете Linux` or `@your_bot поиск Linux`: sends the
  query (one line, up to 300 UTF-16 units) to Mwmbl and Russian Wikipedia in
  parallel. Returns up to three snippets and links, without visiting those links.
  Never put confidential data in a search query.
- Attach a photo, JPEG, PNG or WebP (5 MiB, 12 MP maximum) with the caption
  `@your_bot что здесь?`. Install the local vision model with `ollama pull qwen3-vl:2b`.
  Ollama listens on `127.0.0.1:11434` and retains the image model for one minute.
  While processing, the bot shows the Telegram typing indicator. If Telegram
  drops a file lookup, the bot retries and can use another available photo size.
  For text, caption the image `@your_bot прочитай текст` to run local OCR
  (`apk add tesseract-ocr tesseract-ocr-data-rus tesseract-ocr-data-eng`).
- `@your_bot py print(6 * 7)` or attach a UTF-8 `.py` file (up to 16 KiB) with
  `@your_bot запусти`. Runs CPython under Wasmtime with no network, inherited
  environment or host directories except the read-only Python standard library.
  Limits: 3 seconds, 64 MiB of WebAssembly linear memory, 5 billion fuel units,
  8 KiB of output. Some native modules and third-party packages are unavailable.

For Python on Alpine, install `wasmtime` (tested with 50.0.1) and use a trusted
[CPython WASI build](https://github.com/brettcannon/cpython-wasi-build/releases/tag/v3.15.3).
Verify `python-3.15.3-wasi_sdk-33.zip` against the release SHA-256 before
extracting it. As an unprivileged user in the extracted directory, run
`wasmtime compile -W fuel=5000000000 -o python.cwasm python.wasm`.
Install `python.cwasm`, `LICENSE` and `lib/` under `/usr/local/lib/openiris-python/`
as root, with directories mode 0755 and files 0644. The bot must run unprivileged
and have no write access to this tree. Recompile after upgrading Wasmtime.
Never install user-provided precompiled modules. There is no native Python fallback.

To exercise the local Python runtime, OCR, vision and a live web search for Linux:
`OPENIRIS_TEST_TOOLS=1 go test ./internal/openiris -run '^TestMention(InstalledTools|LocalVision)$' -count=1 -v`.

## running
Native build dependencies: C compiler, `pkg-config`, OpenSSL 3, SQLite 3, and
`libsignal-protocol-c` (including development headers). On Gentoo:

```bash
sudo emerge --oneshot net-libs/libsignal-protocol-c dev-libs/openssl dev-db/sqlite
```

1. copy `cfg.kdl.example` to `cfg.kdl`
2. define `token` and `allowed-chat-id`
3. execute:

```bash
go run ./cmd/openiris/main.go
```
