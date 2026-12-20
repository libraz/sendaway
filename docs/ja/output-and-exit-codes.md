# 出力と終了コード

sendaway が追加する行はすべて `[sendaway] ` で始まり、stderr に出ます。stdout と stderr が同じファイルの場合、これらの行とコマンドの出力は到着した順に現れます。行は実行の `output.log` にも書き込まれます。

プレースホルダー：`<host>` は ssh の別名、`<id>` は `r-20250101-120000-ab12` のような実行 ID、`<n>` は数値です。

## 通常の実行で出る行

現れる順に並べています。

| 行 | 出る場面 |
|---|---|
| `waiting for lock (held by: <argv>, <time>, run <id>)` | プロジェクトの同じコピー（主コピーまたは同じ[スロット](configuration.md#slots)）の別の実行がローカルロックを保持しているとき。保持者の記録が読めない場合は `waiting for lock (held by unknown)`。 |
| `waiting for remote lock (held by run <id>, <label>, <time>)` | ホスト側のそのコピーのロックが、たとえば別のワークステーションや、このワークステーション上の別のセッションによって保持されているとき。`<label>` は一致した `remote:` ルールかコマンドの名前。`fetch`、`forget`、退避が保持している場合、行は `(held by <fetch\|forget\|evict>, <time>)`。保持者にラベルがなければ `(held by run <id>, <time>)`、記録を読めなければ `(held by unknown)`。名前が挙がる保持者は、少し前に終わった実行かもしれない（[FAQ](faq.md#ロックの待機)を参照）。 |
| `remote clock differs from local by <d>; make may misjudge mtimes` | 時計の差が 2 秒を超えたとき。 |
| `remote state missing; locally deleted files may linger — run 'sendaway forget' to start clean` | ホストにプロジェクトのディレクトリはあるが、前回の push の記録がないとき。 |
| `previous sync to this copy did not finish; build outputs may be stale — run 'sendaway forget' to start clean` | このコピーに最後に push したホストのセッションが、調整した更新時刻を記録する前に終わったとき（たとえばホストのプロセスが強制終了されたとき）。コピーに、ソースより古いビルド生成物が残っている可能性がある。 |
| `cannot adjust mtimes: <error>` | ホストが、置き換えられたファイルの更新時刻を読めなかった、戻せなかった、上げられなかった、または保存できなかった（[動作の仕組み](how-it-works.md#4-セッション)を参照）。実行は続く。 |
| `cannot measure free space on <path>: <error>` | ホストが空き容量を読めなかったとき。`min_free` のチェックなしで実行は続く。 |
| `freed <size> (removed <root>, last used <age> ago)` | `min_free` に届くよう、ホストが使われていないコピー（ほかのプロジェクトのもの、またはこのプロジェクト自身のスロット）を削除したとき。削除したコピーごとに 1 行。 |
| `largest sendaway copies on this filesystem:` と、それに続く最大 5 行の `  <size>  <root>  (last used <age> ago[, in use][, this copy])`、および `sendaway copies hold <size> of <size> used on <path>` | 空き容量不足でホストが拒否する前に表示され、何がファイルシステムを使っているかを示す。そのファイルシステム上のすべての sendaway のコピーを、大きい順（同じサイズなら root 順）に載せる。`in use` はロックが保持されているコピー、`this copy` はこのプロジェクト自身のコピー。最後の行は最も外側のコピーだけを合計し、使用量を読めないときは出ない。 |
| `<host> <os>-<arch> · sync <s>s · run <id>` | push の完了後に 1 回出る開始行。`<os>-<arch>` はホストのもので、たとえば `linux-amd64`。スロットでは、ホストの部分が `<host> slot <n>` になる。実行 ID は、トレーラーと `sendaway ps` の `RUN` 列にあるものと同じ。 |
| `commit <sha>` または `commit <sha> with overlays: <paths>` | `sendaway run --commit` の実行で、開始行の直後に出る。`<sha>` は先頭 12 桁。名前が出るオーバーレイのファイルは最大 5 つで、残りは `, and <n> more`。 |
| `some files vanished during sync` | 転送中にファイルが消えたと rsync が報告したとき。 |
| `not sent (secret-like): <path>, ...` | シークレットのルールまたは `exclude:` で送られなかったファイル。 |
| `tree is <x> MiB, over 256 MiB; largest: <path> (<x> MiB), ...` | マニフェストが 256 MiB を超えたとき。大きい順に 5 つのファイル名を挙げる。 |
| `symlinks pointing outside the repository are sent but dangle on the host: <path>, ...` | ルートの外へ出るシンボリックリンク。 |
| `name differs only in case from the file on disk (case-only rename?): <path>, ...` | 大文字小文字を区別しないファイルシステムで、転送された名前の大文字小文字がディスク上のファイルと異なるとき。 |
| prepare の出力 | `prepare:` コマンドの出力。各行に接頭辞が付く。 |
| （コマンドの出力） | 接頭辞なし。 |
| `artifacts not collected: <path> (<reason>), ...` | 失敗した実行の後、artifacts が拒否されたとき（`symlink`、`elf`、`macho`、`pe`、`ar`、`limit`）。コピー自体が失敗した場合は `artifacts not collected: <error>`。 |
| `remote run modified <n> synced files (not copied back): <paths> … and <k> more — add this target to local: or list the files in pull:` | コマンドが、回収されていない同期済みファイルを変更、置換、削除したとき。挙げるパスは最大 5 つで、`… and <k> more` は 5 つを超える場合にだけ付く。 |
| `<host> exit <n> · <s>s · run <id> · log <path>` | トレーラー。コマンドがシグナルで死んだ場合は、`exit <n>` が `killed by signal <n>` に置き換わる。`<path>` は実行の `output.log`。スロットでは、ホストの部分が `<host> slot <n>` になる。 |
| `pulled files are in <dir>` | `pull:` のファイルを回収した `--commit` の実行が成功した後に出る。ファイルはプロジェクトのツリーではなく `<dir>` に保存される。 |
| `prune run records: <error>` | 実行自身の記録を書いたあと、古い[実行記録](how-it-works.md#9-実行記録)の削除に失敗した。 |
| `prune exports: <error>` | コミットの実行のローカルのエクスポートの削除に失敗した。実行自身の結果には影響しない。 |

トレーラーは、完了した実行の最後の行です。中断された後にも出力され、その場合は shim を中断したシグナルについて `killed by signal <n>` となります。

## フォールバック

| 行 | 意味 |
|---|---|
| `<host> unreachable (<reason>), running locally` | ホストが応答する前にネットワーク経路が失敗したため、コマンドを下げた優先度でローカル実行する。`<reason>` は `Could not resolve hostname`、`Connection timed out`、`Operation timed out`、`No route to host`、`Connection refused`、`Network is unreachable` のいずれか。 |

`sendaway run --commit` の実行はフォールバックしません。下の失敗の行を参照してください。

## 失敗の行（終了コード 125）

失敗した実行は、次のいずれかを最後の行として表示し、終了コード 125 で終わります。トレーラーは出力されません。`pull` の行はコマンドが成功した後に出るので、末尾に `— the command exited 0 · run <id> · log <path>` が付きます。

| 行 | 原因 |
|---|---|
| `usage error: <detail>` | `run` または `ps` への引数が誤っている。たとえば `--commit needs a revision`、`--overlay needs --commit`、`unknown run option "<arg>"`。`run` の場合は[コマンドリファレンス](cli.md#run)にある。 |
| `--commit <rev>: not a commit` | `<rev>` がコミットでない、または空。 |
| `overlay "<path>" matches no file in the working tree or the commit` | 何も選ばないオーバーレイ。ほかのオーバーレイの失敗は `overlay "<path>" is not a clean root-relative path`、`overlay "<path>": <git error>`、`overlay "<a>" needs "<b>", which is a file in the commit; overlay "<b>" as well`。 |
| `cwd <path> does not exist in commit <sha>` | 追跡済みまたは無視されていないファイルがあるのにコミットにはないディレクトリからの `--commit` の実行。 |
| `commit <sha> has paths that differ only in case ("<a>", "<b>"), and <dir> is case-insensitive` | 大文字小文字を区別しないファイルシステムでは、ローカルのエクスポートがファイルを失ってしまう `--commit` の実行。 |
| `export: <error>` | コミットのローカルのエクスポートを準備できなかった。たとえば LFS オブジェクトがない。 |
| `<host> unreachable (<reason>); a --commit run does not fall back to a local run` | ホストが応答する前に到達できなかった。 |
| `sync failed: files vanished from the export` | 同期中に `--commit` の実行のエクスポートのファイルが消えた。 |
| `<file>:<line>: <message>` | `.sendaway.yml` かユーザー設定が不正。たとえば `slots must be a whole number from 0 to 8`。 |
| `SENDAWAY_SLOT=<n> is not enabled: slots is <N> in .sendaway.yml` | `SENDAWAY_SLOT` が、プロジェクトの有効にしていないスロットを指している。 |
| `SENDAWAY_SLOT="<value>" is not a slot number` | `SENDAWAY_SLOT` が 0 以上の整数でない。 |
| `no host configured (set host: or a matching route in <path>)` | 既定のホストがなく、一致するルートもない。 |
| `git rev-parse: <git stderr>` | git がプロジェクトのトップレベルを報告できなかった。たとえばリポジトリの外。 |
| `.sendaway.yml must sit at the git top level` | 設定がリポジトリのサブディレクトリにある。 |
| `git worktrees are not supported` | `.git` がディレクトリでない。 |
| `git submodule "<path>" is not supported` | ツリーにサブモジュールがある。 |
| `nested git repository "<path>" is not supported` | 独自のリポジトリを含むディレクトリがある。 |
| `path "<path>" is not stored in NFC on disk; rename to NFC` | ASCII でない名前が別の Unicode 形式で保存されている。 |
| `argv[0] "<name>" contains '='` | コマンドの単語が代入のように見える。 |
| `local lock: <error>` | ローカルロックを取得できなかった。 |
| `protocol mismatch: local sendaway <v> speaks protocol <n>, remote sendaway <v> speaks protocol <n>; install the same version on both sides` | 両端のプロトコルが異なる。 |
| `connection lost during sync — nothing ran` | push が終わる前に接続が切れた。コマンドは開始していない。 |
| `connection lost during run — result unknown` | push の後に接続が切れた。コマンドは実行された可能性がある。 |
| `sync failed: <error>` | rsync が失敗した。 |
| `remote clock differs from local by <d> (limit <d>); sync the clocks` | 時計の差が 60 秒を超えた。 |
| `remote lock: <error>` | ホストのロックを取得できなかった。 |
| `remote disk low: <free> free on <path>, min_free is <min>; removed <n> other copies — clean build outputs in this project or lower min_free` | 使われていないコピーを削除しても `min_free` に届かなかった。`; removed <n> other copies` は、コピーを削除した場合にだけ付く。 |
| `prepare <command> exited <n>` | `prepare:` のコマンドが失敗した。 |
| `pull refused: <path> (<reason>), ...` | `pull:` のパスがホストにない（`missing`）、シンボリックリンク（`symlink`）、ネイティブバイナリ（`elf`、`macho`、`pe`、`ar`）、アーカイブ（`archive`）である。何もコピーされない。 |
| `pull destination <path> is a symlink; refusing to write through it` | ローカルの宛先にシンボリックリンクが含まれる。 |
| `pull failed: <error>` | 回収のコピーが失敗した。 |
| `protocol error from remote-exec: <error>` | ホストが想定外のフレームを送った。 |
| `remote-exec exited <n> without a result` | ホストのプロセスが、exit フレームなしで終了した。 |
| `remote-exec ended before the push` | ホストのセッションが、準備できる前に終了した。 |
| `cancelled` | ホストがセッションを停止した（cancel、接続の切断、ping が 30 秒途絶えた場合）。 |
| `record run: <error>` | 実行の `meta.json` を書き込めなかった。 |
| ssh 自身のメッセージ | hello の前に、フォールバックの対象でない理由で接続が失敗した。たとえば `Permission denied (publickey).` や `Host key verification failed.`。ssh の stderr がそのまま表示される。空の場合、行は `remote-exec exited <n> without a result` になる。 |

`sendaway ps` は、問い合わせられなかったホストごとに `[sendaway] <host>: <reason>` を表示します。文言は実行と同じです（`protocol mismatch: ...`、ssh のメッセージ）。ほかのホストを表示した後、終了コード 125 で終わります。ユーザー設定にホストがなければ `no host configured in <path>` で失敗します。

実行以外のコマンドも、失敗時は同じ `[sendaway] <message>` の形で表示します。たとえば `[sendaway] fetch failed: <error>`、`[sendaway] no runs recorded`（プロジェクトの外での `last`）、`[sendaway] unknown command "<name>" (see 'sendaway help')` です。

## 実行の選択

`fetch` と `last` は、実行を選べないとき、次のいずれかを表示して 125 で終わります。`fetch` はプロジェクトのルートと `SENDAWAY_SLOT` で選ばれたスロットを使い、`last` はルートだけを使います。

| 行 | 原因 |
|---|---|
| `usage error: --run needs a run id` | `--run` が最後の引数になっている。 |
| `invalid run id "<id>"` | 値が `r-<yyyymmdd>-<hhmmss>-<16 進 4 桁>` の形でない（空の値を含む）。`-` で始まる値は ID として読まれる。 |
| `run "<id>" not found` | その ID の実行ディレクトリがない。 |
| `run "<id>" has no record yet (still running or abandoned)` | 実行に `meta.json` がない。実行中か、shim が死んだ。 |
| `run "<id>" belongs to "<root>", not this project` | その実行は別のプロジェクトで記録された。 |
| `run "<id>" ran in slot <n>, not slot <m>` | `fetch --run` が、このプロジェクトの別のスロットの実行を指している。`<n>` は実行のスロット、`<m>` は選択中のスロット。 |
| `run "<id>" is not the latest run of this copy; the host copy has changed since` | `fetch --run` が、同じルートとスロットに、より新しい記録がある実行を指している。 |
| `no runs recorded for this project` | このプロジェクトのルートを持つ記録済みの実行がない（`fetch`、`last`）。 |
| `no runs recorded for slot <n> of this project` | `fetch` でスロット `<n>`（0 以外）が選ばれていて、このプロジェクトのルートを持つ記録済みの実行がない。 |
| `no runs recorded for <the main copy\|slot <n>> of this project (latest run is in slot <m>; set SENDAWAY_SLOT=<m>)` | `fetch`：プロジェクトの実行はあるが、選択中のコピーにはない。スロット 0 の実行が最新のときは、ヒントが `unset SENDAWAY_SLOT` になる。 |

## 終了コード

![実行が終わりうる場所を示す図です。設定の誤り、認証・ホスト鍵の失敗、同期や prepare の失敗、接続断、pull の拒否は 125 で終わり、ホストに到達できないときは手元で実行し、それ以外はコマンド自身の終了コードやシグナルがそのまま返ります。](../images/outcomes-ja.svg)

| コード | 意味 |
|---|---|
| `0`-`255` | コマンド自身の終了コード。そのまま返る。 |
| シグナルで死んだ場合 | sendaway も同じシグナルで終了する。shim のプロセスでそのシグナルが無視されている場合は、128 にシグナル番号を足した値で終了する。 |
| `125` | sendaway が失敗した、または実行を完了または回収できなかった。最後の `[sendaway]` 行に理由が書かれる。 |

補足：

- コマンドが正常に終了した場合は、その終了コードが返ります。コマンド自身が 125 を選んだ場合も同じです。コマンドの 125 と sendaway の 125 は、トレーラーの有無で区別できます。
- ホスト上でシグナルによって死んだコマンドは `killed by signal <n>` と報告され、shim もそのシグナルで死にます。シェルから見た終了ステータスは、128 にシグナル番号を足した値です。
- shim への割り込み（Ctrl-C、SIGTERM、SIGHUP）は、リモートのプロセスグループを停止し、`killed by signal <n>` のトレーラーを表示して、shim をそのシグナルで終了させます。
- `pull:` のパスの回収中に失敗した場合（`pull refused`、`pull destination`、`pull failed`）は、コマンド自身が 0 で終了していても、終了コードは 125 です。
- `sendaway doctor` は、1 つでも `FAIL` があれば 125 で終了します。`warn` は数えません。
- ローカル実行へフォールバックした実行の終了コードは、ローカルのコマンドのものです。
