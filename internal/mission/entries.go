package mission

import "encoding/json"

// Entry is one validated registry binding. Raw holds the saved facts for
// disconnected checkouts; never project the record itself to a browser.
type Entry struct {
 Root, Config, File string
 Raw json.RawMessage
}
