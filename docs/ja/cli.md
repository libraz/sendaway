# コマンドリファレンス

```
sendaway <command> [arguments]
```

バイナリが `sendaway` として動作するのは、その名前で起動された場合だけです。それ以外の名前（shim のリンク）で起動されると、そのコマンドの shim として動作し、下の表は無視されます。

| コマンド | 目的 |
|---|---|
| [`init`](#init) | カレントディレクトリ用の `.sendaway.yml` を書く |
| [`install-shims`](#install-shims) | PATH shim をリンクし、PATH の行を表示する |
| [`doctor`](#doctor) | shim、rsync、control ディレクトリ、各ホストを確認する |
| [`which`](#which) | コマンドの実行先を表示する |
| [`run`](#run) | ルールを無視して、ホストでコマンドを実行する。`--commit` ではコミットを実行する |
| [`local`](#local) | ルールを無視して、ローカルでコマンドを実行する |
| [`fetch`](#fetch) | ホストのパスを、このコピーの実行にコピーする |
| [`runs`](#runs) | 記録された実行を一覧する |
| [`ps`](#ps) | 設定された各ホストの実行と負荷を表示する |
| [`last`](#last) | このプロジェクトの最新の実行、または指定した実行を要約する |
| [`shell`](#shell) | ホスト上のプロジェクトディレクトリでログインシェルを開く |
| [`forget`](#forget) | プロジェクトのコピーと状態をホストから削除する |
| [`version`](#version) | バージョンとプロトコルを表示する |
| [`help`](#help) | コマンド一覧を表示する |

終了コードの一般則：成功なら 0、sendaway が失敗したら 125 です。`run` はコマンド自身の終了コードかシグナルで終わります。失敗時は stderr に `[sendaway] <reason>` を表示します。引数の数が違う場合は `[sendaway] usage error: <detail>` を表示します。詳細は[出力と終了コード](output-and-exit-codes.md)にあります。

ホストと通信するコマンド（`run`、`fetch`、`shell`、`forget`）には、カレントディレクトリより上にある `.sendaway.yml` と、[ユーザー設定](configuration.md#ユーザー設定)で決まるホストが必要です。ない場合は `.sendaway.yml not found above the current directory` か `no host configured (set host: or a matching route in <path>)` で失敗します。`ps` は[ユーザー設定](configuration.md#ユーザー設定)のすべてのホストに問い合わせるので、プロジェクトは要りません。

## init

```
sendaway init
```

カレントディレクトリにあるマーカーファイルから `.sendaway.yml` を書き、`wrote <path> (N remote, N local, N prepare rules)` と表示します。使われないキーは、コメントアウトした空のリストとして書かれます。ファイルがすでにあれば `<path> already exists` で失敗し、上書きはしません。

| マーカーファイル | 書かれるルール |
|---|---|
| `Makefile` | remote `[make]`、local `[make, format]`、`[make, fmt]`、`[make, format-check]`、`[make, lint]` |
| `CMakeLists.txt` | remote `[cmake]`、`[ctest]` |
| `go.mod` | remote `[go, test]`、`[go, build]`、`[go, vet]` |
| `package.json` と `yarn.lock` | remote `[yarn, test]`、`[yarn, build]`、local `install`、`add`、`remove`、`dev`、`lint`、`format`、prepare は `yarn.lock`、`package.json` に対する `yarn install --immutable` |
| `package.json` と `pnpm-lock.yaml` | remote `[pnpm, test]`、`[pnpm, build]`、local `install`、`add`、`remove`、`dev`、prepare は `pnpm-lock.yaml`、`package.json` に対する `pnpm install --frozen-lockfile` |
| `package.json` と `bun.lock` | remote `[bun, test]`、`[bun, run, build]`、local `install`、`add`、`remove`、`[bun, run, dev]`、prepare は `bun install --frozen-lockfile` |
| `Cargo.toml` | remote `[cargo, test]`、`[cargo, build]`、local `[cargo, fmt]`、`[cargo, add]` |
| `mise.toml` | `mise.toml` に対する prepare `mise trust --yes` と `mise install` |

終了コードは 0 です。失敗した場合や引数が渡された場合は 125 です。

## install-shims

```
sendaway install-shims [names...]
```

各名前を、実行中のバイナリへ `${XDG_DATA_HOME:-~/.local/share}/sendaway/bin` にリンクし（既存のリンクは置き換えます）、リンクした数と PATH の行を表示します。

```
linked 9 shims in /Users/you/.local/share/sendaway/bin

Add this line at the end of ~/.zshrc, after any 'mise activate':

export PATH="/Users/you/.local/share/sendaway/bin:$PATH"
```

名前を省略すると `make cmake ctest go cargo yarn npm pnpm bun` をリンクします。空の名前、`sendaway`、`/` を含む名前は `invalid shim name` で拒否されます。ディレクトリ内にある、シンボリックリンクでない既存のファイルは置き換えません。終了コードは 0 です。失敗した場合は 125 です。

## doctor

```
sendaway doctor
```

結果をセクションごとに表示します。各行は `ok`、`warn`、`FAIL` のいずれかで始まります。

- `shims (<dir>)`：インストール済みの各 shim が PATH の先頭にあるかどうか。メッセージは `<name>: the shim comes first on PATH`、`<name>: <path> comes before the shim; put <dir> first in PATH`、`<name>: not found on PATH; add <dir> to PATH` です。shim が 1 つもなければ `no shims installed; run 'sendaway install-shims'` と表示されます。
- `local tools`：ローカルの rsync（`rsync <version> (protocol <n>)`。プロトコルが 31 未満なら失敗）と、`cm` control ディレクトリ（`<dir> is private (0700)`、`<dir> does not exist yet`、モードが 0700 でなければ失敗）。
- `host <name>`：ユーザー設定にある重複しない各ホストについて、[ビルドホスト](build-host.md#doctor-がホストで確認する項目)に挙げた確認項目。ホストが設定されていなければ `no host configured in <path>` と表示されます。
- `project disk on <host>`：ホストが決まるプロジェクトの中で実行した場合にだけ出ます。選択されたコピーがホスト上にある（またはこれから作られる）場所の空き容量を、`<host>: <size> free at <path> (min_free <size>)`、`min_free` を下回れば `warn`、読めなければ `cannot read free space` で示します。コピーは `SENDAWAY_SLOT` で選ばれたものです。値が不正なら、ここで `FAIL` の行になります。

ssh のプローブは、それぞれ 30 秒でタイムアウトします。`FAIL` の行がなければ終了コードは 0、1 行でもあれば 125 です。`warn` の行は終了コードに影響しません。

## which

```
sendaway which <command> [arguments...]
```

何も実行せずに、カレントディレクトリからこのコマンドラインがどこで実行されるかを説明します。

```
command:  make test
decision: remote (matches remote rule [make])
config:   /Users/you/Projects/app/.sendaway.yml
host:     build01
env forwarded: CI, MAKEFLAGS
env dropped:   MYAPP_TOKEN (secret-like name)
(commands started by a local run stay local)
```

`decision` は次のいずれかです。`local (matches local rule [..])`、`remote (matches remote rule [..])`、`local (no rule matches)`、`local (SENDAWAY_PASSTHROUGH is set)`、`local (.sendaway.yml not found above the current directory)`。最後の 2 つの場合は、`command:` と `decision:` の行だけが表示されます（それに末尾の行が付きます）。ホストが決まらなければ、`host:` は `(none configured)` と表示されます。一覧が空なら `(none)` と表示されます。終了コードは 0 です。設定エラーの場合やコマンドがない場合は 125 です。

## run

```
sendaway run [--commit <rev> [--overlay <path>]...] [--] <command> [arguments...]
```

ルールにかかわらず、ホストでコマンドを実行します。全体の流れは[動作の仕組み](how-it-works.md)にあります。プロジェクトが必要です。終了コードはコマンドのもので、sendaway が失敗した場合は `125` です。コマンドがシグナルで死んだ場合は、sendaway も同じシグナルで終了します。ホストに到達できない場合は、shim と同じようにローカル実行へフォールバックしますが、`--commit` の実行はフォールバックしません。

オプションはコマンドの前でだけ、順不同で解釈されます。`--` で終わり、`-` で始まらない最初の引数でも終わります。オプションの値は、`-` で始まっていても次の引数をそのまま使います。コマンドの前にある、それ以外の `-` で始まる引数は使い方の誤りになるので、`--comit` のような綴り間違いがコマンドとして送られることはありません。

| 行 | 原因 |
|---|---|
| `usage error: --commit needs a revision` | `--commit` が最後の引数です。 |
| `usage error: --commit given twice` | |
| `usage error: --overlay needs a path` | `--overlay` が最後の引数です。 |
| `usage error: --overlay needs --commit` | `--commit` なしの `--overlay` です。 |
| `usage error: overlay "<path>" is not a clean root-relative path` | 空、絶対パス、`.`、または整形済みの形でないオーバーレイです（`./a`、`a/`、`a/../b`）。 |
| `usage error: unknown run option "<arg>"` | コマンドの前にある、それ以外の `-` で始まる引数です。`--commit=<rev>` と `--overlay=<path>` には `(write --commit <rev> / --overlay <path> as two arguments)` が付きます。 |
| `usage error: run needs a command` | コマンドがない、または `--` だけです。 |

### コミットの実行

`--commit <rev>` は、作業ツリーの代わりにコミット `<rev>` を実行します。`<rev>` は git がコミットに解決できるものなら何でも構いません（ブランチ、タグ、`HEAD~1`、短縮 sha）。ロックを待つ前に完全な sha へ解決するので、その間にブランチが動いても実行するものは変わりません。コミットでない値は `--commit <rev>: not a commit` で失敗します。

ホストが受け取るファイルは、コミットのツリーからシークレットセットと `exclude:` のパスを除き、オーバーレイを加えたものです。コミットされていない変更、新しい未追跡ファイル、作業ツリーでローカルに削除されたファイルは送られません。`--overlay <path>` はそれぞれ、ルート相対のファイルまたはディレクトリの作業ツリーでの状態を取ります。変更されたファイルと新しいファイルは送られ、ローカルで削除されたファイルは送るものから外れます。ディレクトリを指定すると、その配下すべてが対象です。作業ツリーにもコミットにもファイルがないオーバーレイは `overlay "<path>" matches no file in the working tree or the commit` で失敗し、オーバーレイの中にあるシークレットらしいファイルは、通常の実行と同じく送られません。

ホストのコピーは本物のリポジトリです。そこで `git rev-parse HEAD` を実行すると完全な sha が出力され、`git ls-files` はコミットのパスを一覧します。このコピーは、同じプロジェクトとスロットの通常の実行が使うものと同じなので、ビルド出力は 2 種類の実行の間で引き継がれます。作業ツリーとコミットで同じファイルは再送されず、更新時刻も保たれます。切り替えたときに消えて再び現れるパスは、置き換えられたものとして扱われます（[動作の仕組み](how-it-works.md#4-セッション)を参照）。

通常の実行との違いがほかに 3 つあります。

- 開始行の次に `commit <12-digit sha>` が出ます。オーバーレイを指定した場合は `commit <12-digit sha> with overlays: <files>` です。名前が出るファイルは最大 5 つで、残りは `, and <n> more` になります。
- ホストに到達できないと、`<host> unreachable (<reason>); a --commit run does not fall back to a local run` で終了コード 125 になります。ローカル実行ではコミットではなく作業ツリーをテストしてしまうためです。同期中にエクスポートからファイルが消えると、`sync failed: files vanished from the export` で実行が失敗します。
- 成功した後に `pull:` で回収したファイルは、プロジェクトのツリーではなく実行記録の `fetched/` ディレクトリに保存され、`pulled files are in <dir>` と表示されます。記録と一緒に削除されます。

適用されるのは、コミットの中ではなく作業ツリーの `.sendaway.yml` です。ルール、`env:`、`prepare:`、`pull:`、`artifacts:`、`exclude:`、`slots`、ホストが対象です。作業ツリーに追跡済みまたは無視されていないファイルがあるのに、コミットには存在しない作業ディレクトリは `cwd <path> does not exist in commit <12-digit sha>` で失敗します。大文字小文字だけが違うパスを持つコミットは、ワークステーションの状態ディレクトリが大文字小文字を区別しないファイルシステムにあると失敗します。コミットにサブモジュールがある場合は、通常の実行と同じく失敗します。

sendaway はコピーごとに準備済みのツリーを `${XDG_STATE_HOME:-~/.local/state}/sendaway/exports/` に保持するので、次回以降のコミットの実行では、違いのあるパスだけが書き換えられます。リポジトリの `.git/index` は書き換えません。14 日使われなかったエクスポートは実行の後に削除され、[`forget`](#forget) はそのコピーのエクスポートを削除します。

## local

```
sendaway local <command> [arguments...]
```

ルールにかかわらず、本物のコマンドをローカルで実行します。`SENDAWAY_PASSTHROUGH=1` を設定するので、コマンドが起動するコマンドもローカルに留まります。コマンドの検索では、shim ディレクトリを飛ばします。プロセスはコマンドに置き換えられるため、終了コードとシグナルはコマンドのものになります。プロジェクトの外でも動作します。コマンドが見つからない場合や起動できない場合は、終了コード 125 です。

## fetch

```
sendaway fetch [--run <id>] <path...>
```

ホスト上のプロジェクトのコピー（`SENDAWAY_SLOT` で選ばれたもの。[スロット](configuration.md#slots)を参照）から、ルート相対のパスを、記録済みの実行の `fetched/` ディレクトリ（`${XDG_STATE_HOME:-~/.local/state}/sendaway/runs/<id>/fetched/`）へ、相対的な配置を保ったままコピーします。ローカルのツリーは変更されません。

fetch が取るのは、ファイルを受け取る実行の時点の内容ではなく、コピーの現在の内容です。別のセッションがそのコピーでコマンドを実行している最中でも同じです。ファイルを受け取る実行は、次のように選ばれます。

- `--run` がなければ、プロジェクトルートがこのプロジェクトで、スロットが選択中のスロットである、最新の記録済みの実行。
- `--run <id>` があれば、その実行。このプロジェクトと選択中のスロットのものであり、かつこのコピーの最新の記録でなければなりません。同じコピーに、より新しい記録がある実行は拒否されます。記録と一致しなくなったコピーの内容を、その記録に入れることになるためです。

`--run` が認識されるのは最初の引数のときだけです。`fetch <path> --run <id>` では、`--run` と ID がパスとして扱われ、下の検査で拒否されます。`-` で始まる値も実行 ID として扱われます。

`pull:` と同じ検査が適用されます。ディレクトリは再帰的にコピーされ、存在しないパス、シンボリックリンク、ネイティブバイナリ、アーカイブは拒否されます（`pull refused: <path> (<reason>)`）。成功時は何も表示しません。終了コードは 0 で、失敗した場合は 125 です。fetch はそのコピーに対するホストのロックを待つので、実行中のコマンドの後ろに並びます。

実行を選べなかった場合は、[実行の選択](output-and-exit-codes.md#実行の選択)の行を表示して 125 で終わります。該当する実行がない場合（プロジェクト、スロット、コピーのいずれか。プロジェクトの別のスロットに実行があれば、選ぶべきスロットも表示します）、`--run` の値が実行 ID の形でない場合・存在しない場合・まだ記録がない場合・別のプロジェクトやスロットのものである場合、そしてコピーの最新の実行でない場合です。パスなしの `fetch --run <id>` は `usage error: fetch needs at least one path` で失敗します。

## runs

```
sendaway runs
```

記録された実行を、新しい順に 1 行ずつ一覧します。

```
r-20250101-120000-ab12  build01  exit 1  42.3s  make test
```

フィールドは、実行 ID、ホスト、結果（`exit N`、`signal N`、sendaway が失敗した場合は `failed`）、所要時間、コマンドラインです。コミットの実行は行末が `  (commit <12-digit sha>)` になります。プロジェクトのツリーが、その実行が見たものと現在異なっていれば、行末に `  (tree changed since this run)` が付きます。コミットの実行には付きません。記録がなければ `no runs recorded` と表示して、終了コード 0 で終わります。

## ps

```
sendaway ps [--all]
```

[ユーザー設定](configuration.md#ユーザー設定)のすべてのホストに、何を実行しているかを尋ねます。プロジェクトの外でも動きます。ホストへは並行に問い合わせ、設定の順に、空行で区切って表示します。

```
build01: 32 CPUs, load 18.20
RUN                     ELAPSED  COMMAND     COPY                                   STATUS
r-20261220-101500-ab12  12m4s    make test*  /Users/alice/Projects/formulon.slot-2  stage 4/12: ctest
```

最初の行は `doctor` が表示するものと同じ CPU の行です（ホストが負荷を報告できないときは `load unknown`）。実行中のコマンドごとに 1 行が付きます。

| 列 | 内容 |
|---|---|
| `RUN` | 実行 ID で、その実行の開始行に表示されるものです。開始行より先にここに現れることがあります。`fetch`、`forget`、退避では `-` です。 |
| `ELAPSED` | 実行がホストにコピーのロックを求めてからの時間です。そのロックの待ち時間も含みます。 |
| `COMMAND` | ラベルです。一致した `remote:` ルールの文面を `.sendaway.yml` に書かれたとおりに表示し（`make test*`）、ルールに一致しなかった場合はコマンドの最初の語のベース名です。`fetch`、`forget`、`evict` はそれぞれの操作を表します。引数と環境は記録されません。 |
| `COPY` | ホスト上のコピーのルートです。 |
| `STATUS` | 実行のステータスファイルの 1 行目、またはなければ `-` です。下を参照してください。 |

`--all` を付けると `idle copies:` が加わり、何も実行していないコピーごとに、`LAST USED` の経過時間と `COPY` を表示します。ディレクトリが消えたコピーには `(missing)` が付きます。状態ディレクトリが削除されたコピーは一覧に出ません。何も実行していなければ、表の代わりに `no runs` と表示します。

時刻はすべてホストの時計で測るので、ワークステーションとホストの時計のずれは表に現れません。到達できないホストや、別のプロトコルで動いているホストは、stderr に `[sendaway] <host>: <reason>` と報告されます。ほかのホストは表示され、終了コードは 125 です。ホストが設定されていなければ `no host configured in <path>` で失敗します。それ以外の引数は `usage error: ps takes only --all` です。表は読むためのもので、レイアウトは安定した形式ではありません。

### ステータス行

ホストは実行ごとにステータスファイルを用意し、そのパスを `SENDAWAY_STATUS` に入れます。prepare のコマンドにも、コマンド本体にも渡されます。スクリプトがここに 1 行書くと、実行中はその行が `STATUS` に表示されます。

```sh
if [ -n "${SENDAWAY_STATUS:-}" ]; then printf '%s\n' "stage 3/12: unit tests" > "$SENDAWAY_STATUS" 2>/dev/null || :; fi
```

ガードがあるので、この変数が設定されないローカル実行でもスクリプトは動き、書き込みに失敗してもビルドは失敗しません。最後の書き込みが優先され、書き込み中に読むと空のステータスが見えることがあります。`ps` はファイルの先頭 4 KiB の 1 行目を読み、最大 80 文字を表示し、制御文字は空白に置き換えます。ファイルは、実行の開始時、コマンドの起動前、実行の終了時に空にされます。以前の実行のステータスが表示されることはありません。

## last

```
sendaway last [--run <id>]
```

記録された実行を要約します。

```
run:      r-20250101-120000-ab12
command:  make test
cwd:      /Users/you/Projects/app
host:     build01
started:  2025-01-01T12:00:00+09:00
duration: 42.3s (sync 0.42s)
result:   exit 1
modified: src/gen.c, src/gen.h
log:      /Users/you/.local/state/sendaway/runs/r-20250101-120000-ab12/output.log
(tree changed since this run)
```

プロジェクト内（カレントディレクトリの上に `.sendaway.yml` がある場合。ファイルの検証はしません）では、そのプロジェクトの最新の実行を、スロットを問わず要約します。プロジェクトの外では、このマシンで最新の実行を要約します。`--run <id>` を指定すると、その実行を要約します。プロジェクト内ではそのプロジェクトのものでなければなりませんが、スロットと古さは問いません。プロジェクトの外では、記録済みの実行ならどれでも受け付けます。`--run` は最初の引数でなければならず、ほかの引数があると `usage error: this command takes no arguments` で失敗します。

コミットの実行では、`command:` の次に `commit:   <full sha>` が加わり、`--overlay` を指定していれば `overlays: <the --overlay values>` も加わります。`error:` は sendaway の内部で失敗した実行に、`modified:` はホストが同期されたファイルを変更した場合に、最後の行はその実行以降にツリーが変わった場合に表示されます。終了コードは 0 で、該当する実行がなければ 125 です。表示される行は、プロジェクト内では `no runs recorded for this project`、プロジェクトの外では `no runs recorded`、`--run` の場合は[実行の選択](output-and-exit-codes.md#実行の選択)の行です。

## shell

```
sendaway shell
```

プロジェクトのホストへの対話的な ssh セッションでプロセスを置き換え、`SENDAWAY_SLOT` で選ばれたコピーのディレクトリ（`cd <root> && exec "$SHELL" -l`）で tty つきで開きます。接続のオプションは実行時と共通ですが、`BatchMode` と `-T` は含まれないので、パスワードのプロンプトも使えます。同期は行われず、ホストには前回の実行が残したままのツリーが見えます。終了ステータスは ssh のものです。失敗した実行のディレクトリをホスト上で調べるために使います。

## forget

```
sendaway forget
```

ホストのプロジェクトのディレクトリと、それに対する sendaway のリモート状態（保存されたマニフェストと prepare のハッシュ）を、そのコピーのホストロックを取得してから削除し、続いて、コミットの実行のローカルのエクスポート（[`run`](#run)を参照）を削除します。ただし、このワークステーションの実行がそのエクスポートを使っていれば削除しません。使われている場合は `local export in use; left in place: <path>` と表示し、終了コードは 0 のままです。削除されるのは `SENDAWAY_SLOT` で選ばれたコピーだけで、ほかのコピーは残ります。成功すると `[sendaway] <host>: removed <copy root> and its state` と表示します。次の実行ではツリー全体が再び送られ、すべての `prepare:` ルールが再実行されます。ローカルの実行記録には触れません。終了コードは 0 です。失敗した場合は 125 です。

## version

```
sendaway version
```

stdout に 2 行を表示します。

```
sendaway <version>
protocol <n>
```

両端が同じプロトコルを報告する必要があります。終了コードは 0 です。

## help

```
sendaway help
```

`-h` と `--help` でも同じです。コマンド一覧を stdout に表示して、終了コード 0 で終わります。引数なしで `sendaway` を実行すると、同じテキストを stderr に表示して、終了コード 125 で終わります。未知のコマンドは `[sendaway] unknown command "<name>" (see 'sendaway help')` を表示して 125 で終わります。

## 内部コマンド

`sendaway remote-exec` は、セッションのホスト側です。sendaway が ssh 経由で起動し、stdin と stdout でフレーム形式のプロトコルを話します。手で実行することは想定されていません。
