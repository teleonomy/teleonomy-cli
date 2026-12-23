# Teleonomy CLI

`teleonomy` creates and opens always-on cloud machines for AI agents, from your terminal. [teleonomy.com](https://teleonomy.com/?utm_source=github&utm_medium=referral&utm_campaign=readme&utm_content=teleonomy-cli)

## Install

For macOS and Linux, on arm64 and amd64:

```sh
curl -fsSL https://teleonomy.com/install | sh
```

It installs the CLI, signs you in through the browser and opens your first machine. The 7-day trial needs a card.

With Homebrew:

```sh
brew install teleonomy/tap/teleonomy
teleonomy config set api_url https://teleonomy.com
teleonomy login
```

## Use

```sh
teleonomy create dev     # Ubuntu 24.04, 2 CPUs, a 10 GB disk, memory up to 8 GB
teleonomy ssh dev        # open it; claude and codex are already there
teleonomy list
teleonomy suspend dev    # keeps memory and files; wakes when you connect
teleonomy delete dev     # kept for 7 days; teleonomy undelete dev brings it back
```

`teleonomy help all` lists every command. The [quickstart](https://teleonomy.com/docs/?utm_source=github&utm_medium=referral&utm_campaign=readme&utm_content=teleonomy-cli) goes from install to an agent at work.

## Releases

Each [release](https://github.com/teleonomy/teleonomy-cli/releases) holds one binary per platform, `teleonomy-<os>-<arch>`, and `checksums.txt` with their SHA-256 sums. The install command checks the sum for you.

## Build from source

With Go:

```sh
git clone https://github.com/teleonomy/teleonomy-cli
cd teleonomy-cli
go build ./cmd/teleonomy
```

Licensed under [Apache-2.0](LICENSE).

## Help

Open an [issue](https://github.com/teleonomy/teleonomy-cli/issues) for a bug or a question. Report a vulnerability [privately](https://github.com/teleonomy/teleonomy-cli/security/advisories/new).
