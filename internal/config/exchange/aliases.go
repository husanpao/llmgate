package exchange

// aliasesOrEmpty renders a missing alias list as an empty array, so an export
// round-trips through an import that requires arrays.
func aliasesOrEmpty(list []any) []any {
	if list == nil {
		return []any{}
	}
	return list
}
