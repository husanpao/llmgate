# 协议层取证：字段顺序 / 浮点 / 工具参数

扫描用例目录 125 个

## 1. 字段顺序（原始字节顺序）

| 路径 | 键顺序 |
|---|---|
| `` | auth_enabled → created_at → enabled → id → insecure_exposed → role → username |
| `[]` | api → doc → env → id → name → npm → protocol → source → synced_at |
| `[].desc` | en → zh |
| `[].headers` |  |
| `[].name` | en → zh |
| `[].options` |  |
| `[].options.rules[]` | use → when |
| `[].options.rules[].when` | client |
| `[].targets[]` | credential → enabled → model_ref → priority → upstream_model → weight |
| `casks[]` | keys → bytes → needs_merge → cask |
| `catalog_sync` | running → status → at → source → providers → models → duration_ms → removed_models → changed_models → changed_providers → removed_providers |
| `choices[]` | index → message → logprobs → finish_reason |
| `choices[].message` | role → content → reasoning_content → refusal |
| `choices[].message.tool_calls[]` | id → type → function |
| `choices[].message.tool_calls[].function` | name → arguments |
| `cleanup` | index → at → cache → usage → merged → log_retention_days → usage_retention_days → sessions → duration_ms → responses → alerts → redact_values → redact_over_limit → migration → logs |
| `cleanup.migration` | cache → responses → logs → usage_hours |
| `config` | custom_types → groups → model → never → record → scope → types → words |
| `config.groups` | custom → network → pii → secret |
| `config.model` | enabled → on_fail → timeout_ms |
| `config.types` | BANK_CARD → ID_NUMBER → PHONE |
| `config.types.BANK_CARD` | action → enabled |
| `config.types.ID_NUMBER` | action → enabled |
| `config.types.PHONE` | action → enabled |
| `content[]` | type → text |
| `content[].input` | city → unit → days |
| `counts` | catalog_models → credentials → keys → routes |
| `data[]` | created → id → object → owned_by |
| `error` | code → message |
| `frame[*].` | id → object → created → model → system_fingerprint → choices → usage |
| `frame[*].choices[]` | index → delta → logprobs → finish_reason |
| `frame[*].choices[].delta` |  |
| `frame[*].choices[].delta.tool_calls[]` | index → function |
| `frame[*].choices[].delta.tool_calls[].function` | arguments |
| `frame[*].content_block` | type → text |
| `frame[*].content_block.input` |  |
| `frame[*].delta` | stop_reason → stop_sequence |
| `frame[*].item` | content → id → role → status → type |
| `frame[*].item.content[]` | annotations → text → type |
| `frame[*].message` | id → type → role → model → content → stop_reason → stop_sequence → usage |
| `frame[*].message.usage` | input_tokens → output_tokens |
| `frame[*].part` | annotations → text → type |
| `frame[*].response` | created_at → error → id → incomplete_details → instructions → max_output_tokens → metadata → model → object → output → parallel_tool_calls → previous_response_id → reasoning → status → store → temperature → text → tool_choice → tools → top_p → usage |
| `frame[*].response.metadata` |  |
| `frame[*].response.output[]` | content → id → role → status → type |
| `frame[*].response.output[].content[]` | annotations → text → type |
| `frame[*].response.reasoning` | effort |
| `frame[*].response.text` | format |
| `frame[*].response.text.format` | type |
| `frame[*].response.tools[]` | description → name → parameters → type |
| `frame[*].response.tools[].parameters` | properties → required → type |
| `frame[*].response.tools[].parameters.properties` | city |
| `frame[*].response.tools[].parameters.properties.city` | type |
| `frame[*].response.usage` | input_tokens → input_tokens_details → output_tokens → output_tokens_details → total_tokens |
| `frame[*].response.usage.input_tokens_details` | cached_tokens |
| `frame[*].response.usage.output_tokens_details` | reasoning_tokens |
| `frame[*].usage` | prompt_tokens → completion_tokens → total_tokens → prompt_tokens_details → completion_tokens_details |
| `frame[*].usage.completion_tokens_details` | reasoning_tokens |
| `frame[*].usage.prompt_tokens_details` | cached_tokens |
| `headers` |  |
| `hourly[]` | input → output → requests → chars → errors → cache_read → cache_write → duration_ms → images → cost → hour → saved_usd → plan_usd → cache_hits → plan_requests → streams → p50_ms → p95_ms → ttft_p50_ms → ttft_p95_ms |
| `impls[]` | file → description → title → source → impl → hooks → options_example |
| `impls[].options_example` | mode → words |
| `impls[].options_example.config` |  |
| `impls[].options_example.mapping` | gpt-4o |
| `impls[].options_example.set` | max_tokens |
| `items[]` | attachment → canonical_model_id → cost → description → family → id → knowledge → last_updated → limit → modalities → name → open_weights → provider → reasoning → reasoning_options → release_date → source → structured_output → temperature → tool_call |
| `items[].attempt_list[]` | message → ok → started_at → route → duration_ms → kind → upstream_model → credential |
| `items[].cost` | input → output |
| `items[].cost.context_over_200k` | input → output |
| `items[].cost.tiers[]` | input → output → tier |
| `items[].cost.tiers[].tier` | size → type |
| `items[].error` | code → message → kind → upstream_status |
| `items[].interleaved` | field |
| `items[].limit` | context → output |
| `items[].modalities` | input → output |
| `items[].reasoning_options[]` | type → values |
| `last` | route → ts → narrative |
| `last.narrative[]` | text → tone |
| `metadata` |  |
| `options` | rules |
| `options.rules[]` | use → when |
| `options.rules[].when` | client |
| `output[]` | content → id → role → status → type |
| `output[].content[]` | annotations → text → type |
| `reasoning` | effort |
| `routes[]` | active → requests → errors → route → clients → reroutes |
| `routes[].clients[]` | active → requests → client → key_name |
| `summary` | output → context → unknown → images → reasoning → locked_sampling |
| `targets[]` | ok → protocol → errors → last_error → concurrency → upstream_model → credential → credential_name → avg_ms → cooldown → cooldown_ms → error_kinds → plan_state → success_rate → last_ok_at |
| `targets[].concurrency` | max → queued → inflight |
| `targets[].error_kinds` | client |
| `targets[].last_error` | message → at → kind |
| `text` | format |
| `text.format` | type |
| `tools[]` | description → name → parameters → type |
| `tools[].parameters` | properties → required → type |
| `tools[].parameters.properties` | city |
| `tools[].parameters.properties.city` | type |
| `tools[].parameters.properties.days` | type |
| `tools[].parameters.properties.unit` | type |
| `types[]` | default → enabled → name → format → group → desc → action → custom → kind → detector → example → shape → effective |
| `types[].desc` | en → zh |
| `types[].name` | en → zh |
| `usage` | prompt_tokens → completion_tokens → total_tokens → prompt_tokens_details → completion_tokens_details |
| `usage.completion_tokens_details` | reasoning_tokens |
| `usage.input_tokens_details` | cached_tokens |
| `usage.output_tokens_details` | reasoning_tokens |
| `usage.prompt_tokens_details` | cached_tokens |
| `usage_24h` | input → output → requests → chars → errors → cache_read → cache_write → duration_ms → images → cost → saved_usd → plan_usd → cache_hits → plan_requests → streams → p50_ms → p95_ms → ttft_p50_ms → ttft_p95_ms |

## 2. 浮点字面量写法

| 路径 | 字面量 | 出现次数 |
|---|---|---|
| `[].cost` | `0.0` | 1 |
| `[].default` | `0.6` | 1 |
| `[].plan_usd` | `0.0` | 1 |
| `[].saved_usd` | `0.0` | 1 |
| `[].value` | `0.6` | 1 |
| `hourly[].cost` | `0.0` | 1 |
| `hourly[].plan_usd` | `0.0` | 1 |
| `hourly[].saved_usd` | `0.0` | 1 |
| `items[].cost` | `0.0` | 2 |
| `items[].cost.cache_read` | `0.03` | 1 |
| `items[].cost.cache_write` | `2.5` | 1 |
| `items[].cost.context_over_200k.cache_read` | `0.144` | 1 |
| `items[].cost.context_over_200k.cache_write` | `12.5` | 1 |
| `items[].cost.context_over_200k.input` | `2.5` | 1 |
| `items[].cost.context_over_200k.output` | `22.5` | 1 |
| `items[].cost.input` | `1.5` | 1 |
| `items[].cost.output` | `2.5` | 1 |
| `items[].cost.tiers[].cache_read` | `0.05` | 1 |
| `items[].cost.tiers[].cache_write` | `12.5` | 1 |
| `items[].cost.tiers[].input` | `2.5` | 1 |
| `items[].cost.tiers[].output` | `3.43` | 1 |
| `items[].plan_usd` | `0.0` | 2 |
| `targets[].success_rate` | `0.8333333333333334` | 1 |
| `temperature` | `1.0` | 1 |
| `temperature` | `1.0e-7` | 1 |
| `top_p` | `1.0` | 1 |
| `top_p` | `0.5` | 1 |
| `usage_24h.cost` | `0.0` | 1 |
| `usage_24h.plan_usd` | `0.0` | 1 |
| `usage_24h.saved_usd` | `0.0` | 1 |

## 3. 工具 arguments 键顺序

| 用例 | 通道 | 工具 | 参数原文 | 键顺序 |
|---|---|---|---|---|
| v1.chat/nonstream_tool_call | chat.message.tool_calls | get_weather | `{"city":"Paris"}` | city |
| v1.chat/nonstream_tool_multi_key | chat.message.tool_calls | get_forecast | `{"city":"Paris","unit":"celsius","days":3}` | city → unit → days |
| v1.chat/stream_tool_call | frame[*].chat.delta.tool_calls | None | `{"city":"Paris"}` | city |
| v1.chat/stream_tool_multi_key | frame[*].chat.delta.tool_calls | None | `{"city":"Paris"` | （非对象/空） |
| v1.chat/stream_tool_multi_key | frame[*].chat.delta.tool_calls | None | `,"unit":"celsius"` | （非对象/空） |
| v1.chat/stream_tool_multi_key | frame[*].chat.delta.tool_calls | None | `,"days":3` | （非对象/空） |
| v1.chat/stream_tool_multi_key | frame[*].chat.delta.tool_calls | None | `}` | （非对象/空） |
| v1.messages/nonstream_tool_multi_key | anthropic.content.tool_use | get_forecast | `{"city": "Paris", "unit": "celsius", "days": 3}` | city → unit → days |
| v1.messages/nonstream_tool_use | anthropic.content.tool_use | get_weather | `{"city": "Paris"}` | city |
| v1.responses/nonstream_tool_call | responses.output.function_call | get_weather | `{"city":"Paris"}` | city |
| v1.responses/nonstream_tool_multi_key | responses.output.function_call | get_forecast | `{"city":"Paris","days":3,"unit":"celsius"}` | city → days → unit |
