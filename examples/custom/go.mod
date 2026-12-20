module example.com/reqpad-custom

go 1.27.3

require github.com/andrdru/reqpad v0.0.0

require gopkg.in/yaml.v3 v3.0.1 // indirect

replace github.com/andrdru/reqpad => ../..
