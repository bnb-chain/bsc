# BEP-732 开发清单

基线是 `bnb-chain/develop@60333e219`。规格参考 [BEP-732 草案 `14d032f`](https://github.com/flywukong/BEPs/blob/14d032f28db34b0e474cffa9bc19ec996c81c1be/BEPs/BEP-732.md)。

## 规格与激活

- [ ] **Activation** — 明确与 Amsterdam 的激活关系，并确认是否沿用首个激活块仅允许 validator 本地出块的限制。§4、§5
- [ ] **Wire rules** — 定义 BAL capability 的协商方式，以及 `NewBlock` 和 `BlocksByRange` 在 BAL 缺失、已裁剪或超限时的回退规则。§4.3、§5
- [ ] **Signing compatibility** — 明确 `SendBid` 签 `RawBid.Hash()`、`SendBidBlock` 签提交的 header hash，并确认 light client / bridge 的 Parlia seal 兼容。§4.1.3、§4.2、§5

## Parallel import 和 local mining

- [ ] **Parent state** — 预检 `N` 的 header、seal 和 BAL，从已验证的 `N-1` 推导只读 `S_N`，验证候选结果能基于 `N.Root` 正常入库。§4.1.1、§4.1.3
- [ ] **Worker scheduling** — 在 validator handover 或本地已 seal 的 BidBlock 等待验证时触发 `N+1` 构建，每次只处理一个接在当前 head 后的待验证父块。§4.1
- [ ] **Parlia context** — 让 snapshot、turn、timestamp 和 `BLOCKHASH` 跟随 `N` 的分支。Epoch 和 breathe block 的查询读取 `S_N`，系统交易在 `N+1` 的独立状态执行。§4.1.1–§4.1.2
- [ ] **Sealing and fallback** — `N` 验证成功、root 匹配且仍是 canonical head 时复用候选结果。实际签名前复核资格和 head，失败或缺 BAL 时取消或回退。§4.1.3、§6

## BAL generation 和验证

- [ ] **BAL parity** — 对比 local mining、`SendBid`、`SendBidBlock` 和 import 的 BAL hash，覆盖系统交易、合约升级、`0 / n+1`、被省略的交易尝试、CAS20 和 payment lane。§4.1.2、§4.2
- [ ] **BAL limits and fallback** — 组装和导入使用相同的 BAL 上限。缺失或不可用的 attachment 走重建，重建结果与 header commitment 不符时判块无效。§4.1.1、§6

## MEV、传播和同步

- [ ] **BidBlock lifecycle** — 复核 builder、MEV-Sentry、validator 使用同一套 BAL RLP 和签名约定，覆盖空 BAL `0xc0`、绑定系统交易签名前后及 parent head 复核。§4.2、§5
- [ ] **BidBlock verification** — 对可用 BAL 做有界 prefetch。区分已确认的无效块、attachment 故障和本地状态错误，再决定是否 revoke。§4.2、§6
- [ ] **EVN and relay** — 接入协商后的 BAL 广播，保证不完整的 `NewBlock` 只影响这条消息，同一 block hash 随后仍可补齐。§4.3
- [ ] **Retrieval and retention** — 验证 `eth/71` 的同步和按 hash 补拉路径，并对齐 `BlocksByRange`、freezer 保留边界和缺失 BAL 的回退行为。§4.3、§6

## 端到端验证

- [ ] **Correctness** — 对固定父块和相同交易序列比较正常构建与提前构建的 state root、receipt root、gas used 和 BAL hash，覆盖父块失败与 reorg。§4.1、§6
- [ ] **Performance** — 固定 import 模式和交易负载，对比串行与重叠构建的 p50/p95，记录 BAL apply、实际重叠时间和候选取消率。§7
