package admit

// ScopeKind 区分限额作用域类型。
type ScopeKind uint8

const (
	// ScopeKey 对应 lg_limit_scope {key, KeyId}。
	ScopeKey ScopeKind = iota + 1
	// ScopeRoute 对应 {route, RouteName}。
	ScopeRoute
	// ScopeKeyRoute 对应 {key_route, KeyId, RouteName}。
	ScopeKeyRoute
	// ScopeTarget 是出站速率的作用域：KeyID = 凭证 id，Route = 上游模型。
	ScopeTarget
)

// LimitScope 限额作用域，对应 lg_limit_scope。
//
// 作为 map / 计数桶的键时可比较，热路径无需拼接字符串。
type LimitScope struct {
	Kind  ScopeKind
	KeyID string
	Route string
}

// String 返回日志 / 指标用的简短标识，如 key:k1、target:c1:gpt-4o。
func (s LimitScope) String() string {
	switch s.Kind {
	case ScopeKey:
		return "key:" + s.KeyID
	case ScopeRoute:
		return "route:" + s.Route
	case ScopeKeyRoute:
		return "key_route:" + s.KeyID + ":" + s.Route
	case ScopeTarget:
		return "target:" + s.KeyID + ":" + s.Route
	default:
		return "scope:unknown"
	}
}

// Text 返回客户端错误文案里的作用域描述，与 lg_web_llm_error:scope_text/1 一致。
func (s LimitScope) Text() string {
	switch s.Kind {
	case ScopeKey:
		return "this API key"
	case ScopeRoute:
		return "model `" + s.Route + "`"
	case ScopeKeyRoute:
		return "this API key on model `" + s.Route + "`"
	case ScopeTarget:
		return "credential `" + s.KeyID + "` model `" + s.Route + "`"
	default:
		return "unknown scope"
	}
}

// BudgetScopeKind 区分预算作用域类型。
type BudgetScopeKind uint8

const (
	// BudgetKey 对应 lg_budget_scope {key, KeyId}。
	BudgetKey BudgetScopeKind = iota + 1
	// BudgetUser 对应 {user, UserId}。
	BudgetUser
	// BudgetTag 对应 {tag, Tag}。
	BudgetTag
)

// BudgetScope 预算作用域，对应 lg_budget_scope。
type BudgetScope struct {
	Kind BudgetScopeKind
	ID   string
}

// String 返回日志用的简短标识。
func (s BudgetScope) String() string {
	switch s.Kind {
	case BudgetKey:
		return "key:" + s.ID
	case BudgetUser:
		return "user:" + s.ID
	case BudgetTag:
		return "tag:" + s.ID
	default:
		return "budget:unknown"
	}
}

// Text 返回客户端错误文案里的作用域描述，与 lg_web_llm_error:scope_text/1 一致。
func (s BudgetScope) Text() string {
	switch s.Kind {
	case BudgetKey:
		return "this API key"
	case BudgetUser:
		return "this user"
	case BudgetTag:
		return "tag `" + s.ID + "`"
	default:
		return "unknown scope"
	}
}

// QuotaKind 是套餐额度的聚合状态，对应 lg_plan:state/1。
type QuotaKind uint8

const (
	// QuotaNormal 额度正常。
	QuotaNormal QuotaKind = iota + 1
	// QuotaReserve 接近额度上限：Erlang 只用于降低候选优先级，不拒绝请求。
	QuotaReserve
	// QuotaExhausted 额度用尽：拒绝，Retry-After 到重置时刻。
	QuotaExhausted
)

// QuotaState 是某凭证的套餐额度状态。
type QuotaState struct {
	Kind       QuotaKind
	ResetsAtMS int64 // 额度重置时刻（UTC 毫秒），仅 QuotaExhausted 有意义
}
