FROM python:3.12-slim-bookworm

RUN python3 -m venv /opt/app-venv && mkdir -p /etc/prism-svc /app/service /app/tests /workspace

COPY prism_core /opt/app-venv/lib/python3.12/site-packages/prism_core
COPY runtime.ini /etc/prism-svc/runtime.ini
COPY service /app/service
COPY tests /app/tests
COPY workspace_readme.md /workspace/README.md

ENV PATH="/opt/app-venv/bin:$PATH"
WORKDIR /app/service
