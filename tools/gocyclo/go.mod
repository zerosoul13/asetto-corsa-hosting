// Pinned CI tool. Run: go tool -modfile=tools/gocyclo/go.mod gocyclo
module github.com/zerosoul13/asetto-corsa-hosting/tools/gocyclo

go 1.27.0

tool github.com/fzipp/gocyclo/cmd/gocyclo

require github.com/fzipp/gocyclo v0.6.0 // indirect
