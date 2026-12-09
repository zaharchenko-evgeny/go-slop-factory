# harbor evaluator

Exports factory tickets into Harbor tasks, runs Harbor benchmark suites, and compares baseline and candidate evaluation reports.

## Config options (`evaluators.<name>`)

| Key | Type | Required | Default | Description |
|-----|------|----------|---------|-------------|
| `adapter` | string | no | entry name | Set to `harbor`. |
| `enabled` | bool | no | `false` | Opt-in flag; `factory eval` requires `--force` when disabled. |
| `suite` | string | no | | Harbor suite path or identifier passed to `--dataset`. |
| `binary` | string | no | `harbor` | Harbor CLI executable name or path. |
| `agent` | string | no | | Agent name passed to Harbor. |
| `model` | string | no | | Model name passed to Harbor. |
| `jobs_dir` | string | no | | Output directory for Harbor job artifacts. |

## Example

```yaml factory
name: demo
evaluators:
  harbor:
    adapter: harbor
    enabled: true
    suite: smoke
```
