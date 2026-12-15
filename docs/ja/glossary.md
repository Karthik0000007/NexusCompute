# 用語集（Glossary）

> 未レビュー：このページの日本語は、まだネイティブスピーカーの確認を受けていません。 / Not yet reviewed by a native speaker.

技術面接で使う言い方をまとめました。日本語の現場では、カタカナや英語のまま言うことも多いので、両方の形を載せています。

| English | 日本語（読み） | 例文 |
| --- | --- | --- |
| reconciliation loop | Reconcile ループ、調停ループ（ちょうてい） | 望ましい状態と実際の状態の差を、Reconcile ループで少しずつ埋めます。 |
| desired / actual state | 望ましい状態 / 実際の状態 | spec が望ましい状態、status が実際の状態です。 |
| level-triggered | レベルトリガー | 「何が変わったか」ではなく、今の状態だけを見て判断します。 |
| idempotency | 冪等性（べきとうせい） | 同じ Reconcile を何回実行しても、Job は1つしかできません。 |
| deterministic naming | 決定的な名前付け | 子の Job の名前は、AIJob の名前と試行回数から決まります。 |
| owner reference | OwnerReference、所有者参照 | AIJob を消すと、OwnerReference で子の Job も消えます。 |
| optimistic concurrency | 楽観的排他制御（らっかんてき はいたせいぎょ） | resourceVersion が古ければ書き込みは失敗するので、読み直してやり直します。 |
| exponential backoff | 指数バックオフ（しすう） | 再試行の間隔を10秒から5分まで倍にしていきます。 |
| bounded retries | 再試行回数の上限 | 上限を超えたら Exhausted にして、無限に再起動しないようにします。 |
| admission | アドミッション、受け入れ判定 | クォータが足りないジョブはキューで待たせます。 |
| admission loop | アドミッションループ | 待っているジョブ全体を見て、順番とノードを1か所で決めます。 |
| node pinning | ノードの固定 | 選んだノードを、必須の node affinity として Pod に書きます。 |
| quota | クォータ、割り当て上限 | テナントごとに GPU の上限を決めています。 |
| multi-tenant | マルチテナント | 1つのクラスタを複数のチームで共有します。 |
| head-of-line blocking | 先頭のジョブが詰まる問題、HOL ブロッキング | FIFO だと、大きなジョブの後ろで小さなジョブが待たされます。 |
| starvation | 飢餓状態（きが）、スタベーション | エージングで、待っている時間が長いジョブの優先度を上げます。 |
| aging | エージング | 待った時間に応じて、実効的な優先度を少しずつ上げます。 |
| fragmentation | 断片化（だんぺんか）、フラグメンテーション | 空いている GPU があっても、ばらばらで使えない状態です。 |
| best-fit / bin packing | ベストフィット、ビンパッキング | 空きがいちばん少なく残るノードを選びます。 |
| Dominant Resource Fairness | DRF | 各テナントで最も多く使っている資源の割合をそろえます。 |
| Jain's fairness index | Jain の公平性指標（こうへいせい） | 1に近いほど、テナント間で公平に分かれています。 |
| gang scheduling | ギャングスケジューリング | 分散学習の Pod は、全部そろって動かせるときだけ起動します。 |
| preemption | プリエンプション | 優先度の高いジョブのために、低いジョブを止めることです。 |
| checkpoint / resume | チェックポイント / 再開 | ノードが落ちても、最後のチェックポイントから再開します。 |
| fencing token | フェンシングトークン | 古い試行が後から書いても、試行番号で分けているので新しい試行は読みません。 |
| taint / toleration | テイント / トレレーション | ノードが応答しないと taint が付き、30秒後に Pod が退避されます。 |
| failure injection | 障害注入（しょうがいちゅうにゅう） | わざとワーカーノードを止めて、復旧を確かめます。 |
| tail latency | テールレイテンシ、p99 | 平均ではなく p95 と p99 を見ています。 |
| cardinality | カーディナリティ | ジョブ ID をメトリクスのラベルに入れると、系列が増えすぎます。 |
| extended resource / device plugin | 拡張リソース / デバイスプラグイン | GPU などのアクセラレータは、拡張リソースとしてスケジューラに見えます。 |
| simulated / measured | シミュレーション / 実測 | 複数ノードの数字はシミュレーションで、kind の数字は実測です。 |
| trade-off | トレードオフ | 詰めて配置すると効率は上がりますが、公平性が下がることがあります。 |
