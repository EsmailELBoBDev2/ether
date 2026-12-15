package app

// The keep schema is registered with the server's migrations. The tier migration
// reads kept titles and bindings. There is no production writer yet.
import _ "github.com/braedonsaunders/ether/internal/keep"
