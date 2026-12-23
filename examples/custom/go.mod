module example.com/reqpad-custom

go 1.27.3

require github.com/andrdru/reqpad v0.0.0

require (
	github.com/itchyny/gojq v0.12.21 // indirect
	github.com/itchyny/timefmt-go v0.1.9 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/andrdru/reqpad => ../..
