# ビルドホスト

ビルドホストは、ssh 経由で到達する Linux マシンです。`sendaway remote-exec` を必要なときに起動し、プロジェクトのコマンドを実行します。デーモンは不要です。

![プロジェクトはホストでも同じ絶対パス（スロットのコピーは `<root>.slot-<n>`）に置かれ、コマンドはログインシェルの下で起動されます。環境変数はホストの HOME・USER・LOGNAME・SHELL・PATH、除外を経た転送変数、SENDAWAY_PASSTHROUGH=1、実行のステータスファイルのパスを入れた SENDAWAY_STATUS からゼロから組み立てられ、転送した値はプロファイルの設定より優先されます。](../images/host-launch-ja.svg)

## 要件

- 鍵認証のみ。`sshd_config` で `AllowAgentForwarding no`、`AllowTcpForwarding no`、`ClientAliveInterval 15` を設定します。
- 時刻同期（chrony など）。時計の差が 2 秒を超えると実行中に通知され、60 秒を超えると実行が失敗します。
- sendaway を実行するユーザーに、git の資格情報、他ホストへの鍵、sudo 権限を持たせません。
- ワークステーションと同じ絶対パスの親ディレクトリ（例：`/Users/<name>`）。そのユーザーが作成し、所有します。`/Users/alice/Projects/big-repo` にあるプロジェクトは、ホスト上の `/Users/alice/Projects/big-repo` へ同期されます。[スロット](configuration.md#slots)のコピーは `/Users/alice/Projects/big-repo.slot-<n>` へ同期されます。
- rsync 3.1 以降。`sendaway` は `/usr/local/bin` に置きます。非ログインの ssh はそこで見つけます。
- 標準出力に何も出力しないログインプロファイルと rc ファイル。
- プロジェクトのパスがあるファイルシステムに、`min_free`（既定 20 GiB）以上の空き容量。下回っていると、実行の前に、そのファイルシステム上の他のプロジェクトのコピーと、このプロジェクト自身の使われていないスロットを、最後に使った時刻が古いものから削除します（[設定](configuration.md#min_free)を参照）。
- ログインプロファイルで PATH に通したプロジェクトのツールチェーン。

ホスト側の sendaway は、ローカルと同じプロトコルである必要があります。どちら側でも `sendaway version` で両方を確認できます。

## セットアップのチェックリスト

1. **専用ユーザーを作成します**。ビルド専用のユーザーを、鍵認証のみで作ります。このユーザーが同期されたツリーをすべて所有します。sudo 権限、git の資格情報、他のマシンへの ssh 鍵は与えません。[セキュリティ](security.md#信頼確認がない理由)の信頼モデルは、ホストに盗む価値のあるものが何もないことを前提にしています。
2. **親パスを作成します**。ワークステーションが使うパスを、そのユーザー所有で作ります。同期は、その下の存在しないディレクトリを `mkdir -p` で作るので、必要なのは親だけです。ワークステーションのパスが `/Users/alice/Projects/...` なら、`/Users/alice` を root で一度作り、ビルド用ユーザーに渡します。
3. **sshd を堅牢化します**。`PasswordAuthentication no`、`AllowAgentForwarding no`、`AllowTcpForwarding no`、`ClientAliveInterval 15` を設定します。クライアントはすでに転送を無効にしていますが、サーバー側の設定により、特定のクライアントの設定に依存しなくなります。
4. **時計を同期します**。chrony などの NTP クライアントを使います。時計がずれると `make` がファイルの時刻を誤判定します。sendaway は 2 秒を超える差を通知し、60 秒を超える差では実行を拒否します。
5. **rsync をインストールします**。3.1 以降を、ディストリビューションのパッケージマネージャで入れます。`rsync --version` で確認し、`protocol version` の行が 31 以上である必要があります。
6. **sendaway をインストールします**。ホストのアーキテクチャ向けにビルドしたものを `/usr/local/bin/sendaway` に置きます（[はじめに](getting-started.md#2-ホスト用の-linux-バイナリをビルドする)を参照）。`ssh build01 sendaway version` がログインシェルなしで動く必要があります。
7. **ログインプロファイルでツールチェーンを PATH に通します**。コマンドは `$SHELL -lc` の下で動くため、コマンドの開始前にログインシェルがプロファイル（bash では `~/.bash_profile` か `~/.profile`）を読みます。コンパイラ、`mise`、`cargo`、`go`、`node`、パッケージマネージャは、そこで見つかる必要があります。対話用の rc ファイルだけで設定した PATH は見えません。
8. **rc ファイルとプロファイルを静かに保ちます**。非ログインの rc ファイルが出力すると、stdout 上のプロトコルのフレームが壊れます。ログインプロファイルの出力は、コマンド自身の stdout に混ざります。バナー、`echo`、`motd` のような出力は、対話端末かどうかの判定で囲みます。
9. **ssh の Host エントリを追加します**。ワークステーション側にエントリを書き、`ssh build01` を一度実行してホスト鍵を登録し、ホストをユーザー設定に加えます（[はじめに](getting-started.md)を参照）。
10. **重いプロジェクトは別に振り分けます**。ホストはプロジェクトのコピーごとに同時に 1 回しか実行せず、別のプロジェクトの実行は同じ CPU を取り合います。ビルドに長くかかるプロジェクトには、`routes:` のエントリで専用のホストを割り当てます（[設定](configuration.md#routes)を参照）。
11. **`sendaway doctor` を実行します**。ワークステーション側で実行します。

## doctor がホストで確認する項目

`sendaway doctor` は、ユーザー設定の各ホスト（デフォルトのホストとルートのホストすべて）について、次のプローブを ssh 経由で実行し、それぞれ `ok`、`warn`、`FAIL` のいずれかを表示します。

| 確認項目 | 成功時の行 |
|---|---|
| `ssh <host> true` が成功する | `<host>: reachable` |
| そのコマンドが stdout に何も出力しない | `<host>: ssh prints nothing on stdout` |
| `sendaway version` が動き、ローカルと同じプロトコルを報告する | `<host>: sendaway <version> (protocol <n>)` |
| `date +%s` がローカルの時計と 2 秒以内に収まる | `<host>: clock within 2s` |
| CPU 数と 1 分間の負荷（`nproc`、`/proc/loadavg`）。情報提供用で、`-j` をホストに合わせるために使えます | `<host>: <n> CPUs, load <load>` |
| インストール済みの各 shim 名がログインシェルで解決できる（`$SHELL -lc 'command -v <name>'`） | `<host>: <path>` |

プロジェクトの中で実行した場合、doctor はさらに、選択されたコピーのルート（プロジェクトのルート、または `SENDAWAY_SLOT` で選ばれたスロットのコピー）の存在する最も近い親ディレクトリについてホスト上で `df -Pk` を実行し、`<host>: <free> free at <path> (min_free <min>)` を表示します。空き容量が `min_free` を下回ると警告になります。

接続に失敗すると、そのホストの確認を中止し、ssh のエラーを表示します。`Host key verification failed` のエラーには、`run 'ssh <host>' by hand once to add the host to known_hosts` というヒントが付きます。

shim のプローブは、プロジェクトが使うコマンドだけでなく、shim ディレクトリにあるすべての shim が対象です。ホストにインストールされていないツールの shim は、`<host>: <name>: not found; a run that sends <name> here fails` を警告として報告します。ホストが受け持つのはそこへ振り分けたプロジェクトだけなので、警告では doctor は失敗しません。そのコマンドをこのホストへ送るプロジェクトがあるなら、ツールをインストールしてください。

doctor は、ホストの rsync、親パス、sshd の設定、sudo 権限を確認しません。これらは上のチェックリストの対象です。

## sendaway がホストに残すもの

| パス | 作成するもの | 削除するもの |
|---|---|---|
| `/usr/local/bin/sendaway` | 運用者 | 運用者 |
| プロジェクトルートの存在しない祖先ディレクトリ（`mkdir -p`） | 同期 | なし |
| `<root>` と `<root>.slot-<n>`。`.git` を含む（ワークステーションから同期され、ホスト上で最小限の `.git/config` が書かれます。`--commit` の実行では `.git/HEAD` と `.git/index` はエクスポートのものです）。コマンドの作業ディレクトリに必要なディレクトリも含む | 同期、remote-exec | `sendaway forget`、`min_free` による退避 |
| `${XDG_STATE_HOME:-~/.local/state}/sendaway/repos/` | remote-exec | なし |
| `repos/<hash>/`（`root`、`manifest`、`prepare.json`、`mtimes.json`、`lock`、`status/` を含む） | remote-exec | `sendaway forget`、退避 |
| `repos/<hash>/status/` のファイル | コマンド（`SENDAWAY_STATUS` 経由） | remote-exec（各実行の開始時と終了時） |
| 強制終了されたプロセスが残した一時ファイル（`repos/<hash>/` の `.<name>.tmp-*`、コピー内の rsync の一時ファイル） | remote-exec、rsync | `sendaway forget`、退避（`.git` の下のものは次の同期でも削除されます） |

`<hash>` は 1 つのコピーを識別し、その中の `root` がコピーのパスを示します。ホストにあるそれ以外のもの、たとえば `~/.config/ccache/ccache.conf` や `~/.cache/go-build` は、sendaway が起動したビルドツールか運用者が作ったものです。sendaway がそれを作ることも削除することもありません。

`sendaway ps --all` は、ホストにあるコピーを、最後に使われた時刻とともに一覧します（[コマンドリファレンス](cli.md#ps)を参照）。
