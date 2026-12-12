module github.com/nebari-dev/llm-serving-pack/limit-checker

go 1.26.10

replace github.com/nebari-dev/llm-serving-pack/shared => ../shared

require github.com/nebari-dev/llm-serving-pack/shared v0.0.0

require (
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	golang.org/x/sync v0.18.0 // indirect
)
