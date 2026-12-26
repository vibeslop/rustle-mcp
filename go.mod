module github.com/vibeslop/rustle-mcp/v2

// Go 1.27.3 is the first to reject certificates signed with the eight eMudhra CA keys
// leaked in October 2026. 1.26.10 has the fix too, but 1.27.0 to 1.27.2 would satisfy it.
go 1.27.3

require (
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
	golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee
)

require (
	github.com/google/btree v1.1.2 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/time v0.7.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	gvisor.dev/gvisor v0.0.0-20250503011706-39ed1f5ac29c // indirect
)
