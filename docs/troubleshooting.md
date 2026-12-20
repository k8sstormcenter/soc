---
title: Troubleshooting
nav_order: 8
---

# Troubleshooting
{: .no_toc }

1. TOC
{:toc}

## `Pixie is not installed in namespace pl`

The soc install stops with this message when Pixie is missing. The stack needs Pixie first. Do [step 1 of the install](install.html#1-install-pixie), then run the soc install again.

## The export does not become ready

`kubectl -n pl rollout status deploy/adaptive-export` times out. The export answers as ready only after its ClickHouse login worked and its tables exist. Read its log:

```sh
kubectl -n pl logs deploy/adaptive-export --tail=50
```

If the log shows a failed login or a certificate error, look at the certificates in the next entry.

## A ClickHouse login fails with a certificate error

The certificates are valid for a year and an upgrade inside the last 30 days makes a new set. If no upgrade ran in that time, they have ended. Make a new set with an upgrade; ClickHouse and the export restart with it:

```sh
helm upgrade soc charts/soc -n honey --timeout 15m
```

The same command repairs a deleted certificate Secret. See [Certificate logins](install.html#certificate-logins).

## The tables are empty

On a quiet cluster this is expected. The daemon only collects when an alert fires, and the sensor only raises alerts after it has learned a workload's profile (at least 10 minutes after the workload starts). Wait for the learning period, then do something the workload never did during learning, for example start a shell in its container.

If `sample_alerts` stays empty after an alert, read the daemon's log:

```sh
kubectl -n pl logs ds/dx-daemon --tail=50
```

## Pixie runs but shows no data on a new kernel

On kernels 6.10 and newer, install Pixie with the loop-limit patch from [step 1](install.html#1-install-pixie).

## Pods are `Pending` or restart with `OOMKilled`

The nodes have too little memory. Pixie reserves 2 GiB on every node and ClickHouse 2 GiB on one node; plan at least 7 GiB per node. With many events the stack needs more.

## The disk fills up

A small setup needs about 60 GB. Lower the ClickHouse volume size in `charts/soc/files/clickhouse/installation.yaml`, or add disk.

## Still stuck

Open an issue at [github.com/k8sstormcenter/soc/issues](https://github.com/k8sstormcenter/soc/issues) with the output of the [check commands](install.html#3-check).
