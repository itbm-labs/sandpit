// This file makes the folder a separate Go module, so that "go vet ./..."
// and "go test ./..." of the main module do not build or run Go files of
// the npm packages in node_modules. Some npm packages have Go files.
module github.com/itbm-labs/sandpit/sdk/typescript

go 1.27.3
