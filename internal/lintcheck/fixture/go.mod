// Lint fixtures for internal/lintcheck. The module path matches the main
// module, so the fixture imports look like real sbxr imports. The stub
// modules let golangci-lint type-check banned imports without a network.
module github.com/albertsko/sbxr

go 1.27

require (
	charm.land/lipgloss/v2 v2.0.0
	github.com/charmbracelet/colorprofile v0.0.0
	github.com/golang/mock v0.0.0
	github.com/knadh/koanf/v2 v2.0.0
	github.com/stretchr/testify v0.0.0
	go.uber.org/mock v0.0.0
	sigs.k8s.io/yaml v0.0.0
)

replace (
	charm.land/lipgloss/v2 => ./stub/lipgloss
	github.com/charmbracelet/colorprofile => ./stub/colorprofile
	github.com/golang/mock => ./stub/golangmock
	github.com/knadh/koanf/v2 => ./stub/koanf
	github.com/stretchr/testify => ./stub/testify
	go.uber.org/mock => ./stub/ubermock
	sigs.k8s.io/yaml => ./stub/k8syaml
)
