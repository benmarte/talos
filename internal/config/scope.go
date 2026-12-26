package config

import "sync"

var checkoutKeys = sync.OnceValue(func() map[string]bool {
	keys := map[string]bool{"PIPELINE_CONFIG": true}
	for _, r := range schema().rows {
		if r.scope == "repo" && r.env != "" {
			keys[r.env] = true
		}
	}
	return keys
})

// CheckoutVariable reports whether an override belongs to the launching
// checkout, not the other projects displayed by the same process.
func CheckoutVariable(key string) bool { return checkoutKeys()[key] }
