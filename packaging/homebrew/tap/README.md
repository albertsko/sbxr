# homebrew-tap

Homebrew formulas for projects by [albertsko](https://github.com/albertsko).

| Formula | Project                                                                                                     |
| ------- | ----------------------------------------------------------------------------------------------------------- |
| `sbxr`  | [albertsko/sbxr](https://github.com/albertsko/sbxr): run untrusted Docker workloads in isolated libkrun VMs |

## Install

`sbxr` requires macOS on Apple Silicon (arm64).

```sh
brew install albertsko/tap/sbxr
```

Homebrew 7.0.13 and later (tested) trust only the formula that a fully qualified install names, so no `brew trust` step is needed. Then follow the [sbxr quickstart](https://github.com/albertsko/sbxr/blob/HEAD/docs/quickstart.md).

## How `sbxr` updates reach this tap

The sbxr release workflow publishes `Formula/sbxr.rb` from the approved release candidate. The formula installs the released `sbxr` archive unchanged: it does not rebuild or re-sign anything, and it has no bottles. Make formula changes in the [sbxr repository](https://github.com/albertsko/sbxr), not in this tap.
