# Prism Service Workspace Guide

This container hosts a Python service outside `/workspace`:

- **Service modules**: `/app/service/` (`config.py`, `router.py`, `cache.py`, `server.py`)
- **Smoke tests**: `/app/tests/test_smoke.py`
- **Runtime configuration**: `/etc/prism-svc/runtime.ini`
- **Virtualenv interpreter**: `/opt/app-venv/bin/python3`

The custom helper package `prism_core` is installed exclusively inside `/opt/app-venv`.
Run tests with:

```sh
/opt/app-venv/bin/python3 -m unittest discover -s /app/tests
```
