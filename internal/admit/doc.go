// Package admit 实现 LiteGate 的流控 / 准入管线（Go 版）。
//
// 单一入口 Limiter.Admit 按固定顺序执行四个阶段：
//
//	预算（含套餐额度） → 限额（RPM/TPM/并发槽位） → 凭证并发（排队） → 出站速率
//
// 行为参照 litegate 的 Erlang 实现：
//
//	lg_router:admit/4        预算 + 限额的调用顺序
//	lg_limiter               分钟桶滑动窗口、TPM 预扣与按实际回补、max_parallel 槽位
//	lg_conc                  凭证 max_concurrency 的 FIFO 排队、queue_limit、queue_wait_ms
//	lg_out_rate              出站 QPM 窗口、放行预占、429 AIMD 反馈
//	lg_budget                UTC 日 / 周 / 月周期与花费累计
//	lg_web_llm_error         429 状态、错误文案与 Retry-After（向上取整秒，最小 1）
//
// 存储与时钟均为接口：默认提供内存实现，集成时替换为项目的存储适配器即可。
// 包内不引入任何第三方依赖。
package admit
