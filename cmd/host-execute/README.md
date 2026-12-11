**Host Execute Service**
---

## Overview

The Host Execute Service is run on the host of a Nova KIND clusters deployment to allow docker containers to execute shell commands on the host.  It is used by the Nova scheduler to handle operations related to KIND cluster management for JIT delete/recreate Standby workload clusters.

This functionality facilitates automated end-to-end testing of JIT delete/recreate Standby on KIND clusters.  It also supports demonstrating JIT delete/recreate Standby operation on KIND clusters quickly and conveniently.

## Client Usage

The Host Execute Service is accessed from KIND containers via posting to the address "http://${KIND_HOST_ADDRESS}:10000/hostexecute".  On linux, KIND_HOST_ADDRESS is "172.17.0.1"; on non-linux, it is "host.docker.internal".

Requests must be POSTed with an `Authorization: Bearer <token>` header whose token matches the one the service was started with; requests without a valid token are rejected with HTTP 401.

## Server Operation

The Host Execute Service executes the string posted to its address using /bin/bash and returns the combined standard output and error to the service caller.  Request bodies are limited to 1 MiB.

## Environment Variables

- `HOST_EXECUTE_AUTH_TOKEN` (required): shared bearer token; the service refuses to start without it, and callers must present it as `Authorization: Bearer <token>`.  The Nova scheduler reads the same variable (set it on the scheduler deployment, backed by a Secret).
- `HOST_EXECUTE_LISTEN_ADDR` (optional): address the service listens on, e.g. "127.0.0.1:10000" (default, localhost only) or "172.17.0.1:10000" (docker bridge, reachable from kind containers on linux).
