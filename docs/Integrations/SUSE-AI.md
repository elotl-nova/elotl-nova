---
title: SUSE AI Stack Interoperability
sidebar_label: SUSE AI
description: SUSA AI Stack Interoperability with Nova
---

## Overview

This document outlines the tested interoperability between Nova and the [SUSE AI](https://www.suse.com/products/ai/) Stack. The goal is to ensure that SUSE AI Stack workloads can be scheduled and run successfully on Nova-managed clusters.

## Tested Configurations

| Component             | Version   |
|----------------------|-----------|
| **Nova**   | v1.2.11   |
| **SUSE AI Stack**    | 1.0         |
| - Ollama            | v0.3.14   |
| - Open WebUI        | v0.3.32   |

## Deployment Environments

| Cloud Provider | Kubernetes Distribution | Status          |
|---------------|-------------------------|----------------|
| AWS (EKS)     | v1.30                   | ✅ Tested & Verified |
| GCP (GKE)     | v1.31.6                 | ✅ Tested & Verified  |

## Key Findings

- **Scheduling SUSE AI Stack**: Nova is capable of scheduling SUSE AI Stack workloads using policies. Scheduling two instances of SUSE AI into two different clusters was tested.
- **SUSE AI Stack compatibility**: No issues observed when running workloads with **Ollama v0.3.14** and **Open WebUI v0.3.32**.

For additional details, refer to the [Nova Documentation](../../intro) and [SUSE AI Stack Documentation](https://documentation.suse.com/suse-ai/1.0/html/AI-deployment-intro/index.html).
