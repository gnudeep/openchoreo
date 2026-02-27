# Production Deployment with Shared Services and AWS DR

This document describes a production-grade deployment of OpenChoreo with:
- **PostgreSQL** as the backend database for the control plane (replacing embedded SQLite)
- **PostgreSQL, Redis, and Kafka** as shared infrastructure services available to workloads
  running in the data plane
- **AWS Disaster Recovery** with managed services and standby EKS clusters

## Table of Contents

1. [Architecture Overview](#1-architecture-overview)
2. [Primary Site Deployment](#2-primary-site-deployment)
3. [Shared Infrastructure Services](#3-shared-infrastructure-services)
4. [How Services Reach the Database, KV, and Kafka](#4-how-services-reach-the-database-kv-and-kafka)
5. [AWS Disaster Recovery Architecture](#5-aws-disaster-recovery-architecture)
6. [Failover Runbook](#6-failover-runbook)
7. [Key Design Decisions](#7-key-design-decisions)

---

## 1. Architecture Overview

```mermaid
graph TB
    Internet(["🌐 Internet / Users"])

    subgraph Primary["Primary Site  (on-prem or primary cloud region)"]

        ExtLB["External Load Balancer\nDNS: api.choreo.example.com\n    *.openchoreoapis.example.com"]

        subgraph CP["Control Plane Cluster"]
            Traefik["Traefik Ingress"]
            API["openchoreo-api"]
            Thunder["Asgardeo Thunder\n(Identity Provider)"]
            CtrlMgr["Controller Manager"]
            Gateway["cluster-gateway\n:8443 (mTLS WebSocket)"]
        end

        subgraph DP["Data Plane Cluster"]
            DPAgent["cluster-agent"]
            Envoy["Envoy Gateway\n:80 / :443"]
            subgraph Org1["Org: wso2-cloud  /  Project: asgardeo  /  Env: development"]
                SvcA["Service A\n(greeter-service)"]
                SvcB["Service B\n(payment-service)"]
            end
            subgraph Org2["Org: foo-corp  /  Project: backend  /  Env: production"]
                SvcC["Service C\n(inventory-api)"]
            end
        end

        subgraph BP["Build Plane Cluster"]
            BPAgent["cluster-agent"]
            Argo["Argo Workflows"]
            Registry["Container Registry"]
        end

        subgraph SharedInfra["Shared Infrastructure"]
            PgB["PgBouncer\n(connection pooler)"]
            PG[("PostgreSQL HA\nPatroni  ·  3 nodes\n\nDBs:\n  openchoreo\n  thunder\n  wso2_cloud_asgardeo\n  foo_corp_backend")]
            Redis[("Redis Cluster\n(Valkey)\n3 primary + 3 replica")]
            Kafka["Apache Kafka\n3 brokers  ·  KRaft\n\nTopics:\n  org.wso2-cloud.*\n  org.foo-corp.*"]
        end
    end

    Internet --> ExtLB
    ExtLB -->|"HTTPS :443"| Traefik
    ExtLB -->|"HTTPS :443"| Envoy

    Traefik --> API
    Traefik --> Thunder

    API -->|"SQL"| PgB
    Thunder -->|"SQL"| PgB
    PgB --> PG

    API -->|"cache / sessions"| Redis

    DPAgent <-->|"WebSocket mTLS"| Gateway
    BPAgent <-->|"WebSocket mTLS"| Gateway

    CtrlMgr -->|"renders + routes\nthrough gateway"| Gateway

    SvcA -->|"SQL"| PgB
    SvcB -->|"SQL"| PgB
    SvcC -->|"SQL"| PgB

    SvcA -->|"GET/SET"| Redis
    SvcB -->|"GET/SET"| Redis
    SvcC -->|"GET/SET"| Redis

    SvcB -->|"produce / consume"| Kafka
    SvcC -->|"produce / consume"| Kafka
```

**ASCII version (same diagram):**

```
  Internet
      │
      ▼
  ┌──────────────────────────────────────────────────────────────────────┐
  │  Load Balancer                                                       │
  │  api.choreo.example.com  ──────────────────────────────────────────► │
  │  *.openchoreoapis.example.com ─────────────────────────────────────► │
  └───────┬──────────────────────────────────────────┬───────────────────┘
          │ HTTPS (platform traffic)                  │ HTTPS (workload traffic)
          ▼                                           ▼
  ┌────────────────────────────────┐    ┌────────────────────────────────────────────┐
  │  CONTROL PLANE CLUSTER         │    │  DATA PLANE CLUSTER                        │
  │                                │    │                                            │
  │  ┌──────────┐                  │    │  ┌─────────────────────────────────────┐   │
  │  │ Traefik  │                  │    │  │  Envoy Gateway  (:80 / :443)        │   │
  │  │ (ingress)│                  │    │  └─────────────────────────────────────┘   │
  │  └─────┬────┘                  │    │                                            │
  │        ├──► openchoreo-api     │    │  ┌─────────────────────────────────────┐   │
  │        │    (SQL → PgBouncer)  │    │  │ Org: wso2-cloud / asgardeo / dev    │   │
  │        │    (cache → Redis)    │    │  │  Service A ──► PgBouncer            │   │
  │        └──► Thunder  (IdP)     │    │  │            ──► Redis                │   │
  │             (SQL → PgBouncer)  │    │  │  Service B ──► PgBouncer            │   │
  │                                │    │  │            ──► Redis / Kafka        │   │
  │  Controller Manager            │    │  └─────────────────────────────────────┘   │
  │  (all CRD reconcilers)         │    │                                            │
  │                                │    │  ┌─────────────────────────────────────┐   │
  │  cluster-gateway :8443         │    │  │ Org: foo-corp / backend / prod      │   │
  │  ◄── WebSocket (data plane)    │    │  │  Service C ──► PgBouncer            │   │
  │  ◄── WebSocket (build plane)   │    │  │            ──► Kafka                │   │
  └────────────────────────────────┘    │  └─────────────────────────────────────┘   │
                                        │                                            │
  ┌────────────────────────────────┐    │  cluster-agent  ◄──WebSocket──► gateway   │
  │  BUILD PLANE CLUSTER           │    └────────────────────────────────────────────┘
  │                                │
  │  Argo Workflows                │
  │  Container Registry            │
  │  cluster-agent ◄──► gateway    │
  └────────────────────────────────┘

  ┌──────────────────────────────────────────────────────────────────────────────────┐
  │  SHARED INFRASTRUCTURE                                                           │
  │                                                                                  │
  │  ┌────────────┐   ┌──────────────────────────────────┐   ┌──────────────────┐   │
  │  │ PgBouncer  │──►│  PostgreSQL HA  (Patroni, 3 nodes)│   │  Redis Cluster   │   │
  │  │ :5432      │   │                                  │   │  (Valkey)        │   │
  │  │ (pooler)   │   │  Databases:                      │   │  3 primary       │   │
  │  └──────┬─────┘   │  • openchoreo      ← CP          │   │  3 replica       │   │
  │         ▲         │  • thunder         ← CP          │   └──────────────────┘   │
  │         │         │  • wso2_cloud_*    ← user svcs   │                          │
  │  connections      │  • foo_corp_*      ← user svcs   │   ┌──────────────────┐   │
  │  from all         └──────────────────────────────────┘   │  Apache Kafka    │   │
  │  services                                                 │  (3 brokers      │   │
  │                                                           │   KRaft mode)    │   │
  │                                                           │                  │   │
  │                                                           │  Topics:         │   │
  │                                                           │  org.wso2-cloud.*│   │
  │                                                           │  org.foo-corp.*  │   │
  │                                                           └──────────────────┘   │
  └──────────────────────────────────────────────────────────────────────────────────┘
```

---

## 2. Primary Site Deployment

### Control Plane

The control plane today uses embedded SQLite for the OpenChoreo API and Asgardeo Thunder.
For production this must be replaced with PostgreSQL.

**Databases needed on PostgreSQL:**

| Database | Used by | Purpose |
|---|---|---|
| `openchoreo` | openchoreo-api | Platform state (orgs, projects, components, etc.) |
| `thunder` | Asgardeo Thunder | Identity, sessions, OAuth clients |

**Helm values to switch from SQLite to PostgreSQL:**

```yaml
# values-cp-prod.yaml

openchoreoApi:
  database:
    type: postgres
    host: pgbouncer.shared-infra.svc.cluster.local
    port: 5432
    name: openchoreo
    existingSecret: openchoreo-pg-credentials   # Secret with PGUSER and PGPASSWORD

thunder:
  config:
    database:
      identity:
        type: postgres
        host: pgbouncer.shared-infra.svc.cluster.local
        port: 5432
        name: thunder
        existingSecret: thunder-pg-credentials
      runtime:
        type: postgres
        host: pgbouncer.shared-infra.svc.cluster.local
        port: 5432
        name: thunder
        existingSecret: thunder-pg-credentials
```

### Data Plane

No changes required for the data plane Helm installation. The data plane itself does not use
a database — it runs user workloads that connect to shared infrastructure independently.

### Build Plane

No database required. Argo Workflows persists workflow state in Kubernetes resources (CRDs)
in its own namespace.

---

## 3. Shared Infrastructure Services

These services run outside the Kubernetes clusters as managed or self-hosted infrastructure,
accessible to both the control plane and all user workloads across organizations.

### PostgreSQL HA (Patroni)

```
┌─────────────────────────────────────────────────────────┐
│  PostgreSQL HA Cluster                                  │
│                                                         │
│  ┌──────────────┐  ┌──────────────┐  ┌──────────────┐ │
│  │  pg-node-1   │  │  pg-node-2   │  │  pg-node-3   │ │
│  │  (primary)   │  │  (standby)   │  │  (standby)   │ │
│  └──────┬───────┘  └──────────────┘  └──────────────┘ │
│         │  Patroni (etcd-backed leader election)        │
│         ▼                                               │
│  ┌──────────────┐                                       │
│  │  PgBouncer   │  ← single connection endpoint        │
│  │  port 5432   │    for all clients                   │
│  └──────────────┘                                       │
└─────────────────────────────────────────────────────────┘

Databases:
  openchoreo          → OpenChoreo API
  thunder             → Asgardeo Thunder
  wso2_cloud_*        → Org wso2-cloud workloads (one DB per project or shared)
  foo_corp_*          → Org foo-corp workloads
```

**Why PgBouncer?** Kubernetes workloads can open many short-lived connections. PgBouncer
pools them so PostgreSQL is not overwhelmed. All clients connect to PgBouncer; PgBouncer
maintains a fixed pool to PostgreSQL.

### Redis / Valkey Cluster

```
┌────────────────────────────────────────────────────────┐
│  Redis Cluster (Valkey)                                │
│                                                        │
│  Shard 0          Shard 1          Shard 2            │
│  ┌──────────┐     ┌──────────┐     ┌──────────┐       │
│  │ primary  │     │ primary  │     │ primary  │       │
│  │ replica  │     │ replica  │     │ replica  │       │
│  └──────────┘     └──────────┘     └──────────┘       │
│  slots 0-5460  slots 5461-10922  slots 10923-16383     │
└────────────────────────────────────────────────────────┘

Key namespaces (by prefix):
  choreo:*          → OpenChoreo API (session tokens, rate limiting)
  wso2-cloud:*      → Org wso2-cloud workload cache
  foo-corp:*        → Org foo-corp workload cache
```

### Apache Kafka (KRaft mode)

```
┌────────────────────────────────────────────────────────┐
│  Kafka Cluster (KRaft, no ZooKeeper)                  │
│                                                        │
│  ┌──────────┐   ┌──────────┐   ┌──────────┐          │
│  │ broker-0 │   │ broker-1 │   │ broker-2 │          │
│  │ (ctrl+   │   │          │   │          │          │
│  │  broker) │   │          │   │          │          │
│  └──────────┘   └──────────┘   └──────────┘          │
│                                                        │
│  Topic naming convention (org-scoped):                │
│    org.wso2-cloud.asgardeo.payments                   │
│    org.wso2-cloud.asgardeo.orders                     │
│    org.foo-corp.backend.inventory-events              │
└────────────────────────────────────────────────────────┘
```

Topic naming is org-scoped to ensure tenant isolation and to make Kafka ACLs manageable.
Each organization gets its own prefix; brokers enforce ACLs so services in `wso2-cloud`
cannot read or write `foo-corp` topics.

---

## 4. How Services Reach the Database, KV, and Kafka

User services running in the data plane reach shared infrastructure via **ExternalName Services**
or direct hostname references injected as environment variables through OpenChoreo's
`SecretReference` and `ConfigurationGroup` resources.

```
User service (pod in dp-wso2-cloud-asgardeo-dev-*)
  │
  │  DATABASE_URL=postgres://user:pass@pgbouncer:5432/wso2_cloud_asgardeo
  │  REDIS_URL=redis://redis-cluster:6379
  │  KAFKA_BROKERS=kafka-0:9092,kafka-1:9092,kafka-2:9092
  │
  └──► PgBouncer :5432 ──► PostgreSQL primary
  └──► Redis Cluster :6379
  └──► Kafka Brokers :9092
```

### Injecting credentials with SecretReference

Credentials for each organization's database user are stored in the control plane's secret
store and synced to the data plane namespace via External Secrets Operator:

```yaml
# Platform Engineer creates this once per org/project
apiVersion: openchoreo.dev/v1alpha1
kind: SecretReference
metadata:
  name: db-credentials
  namespace: wso2-cloud
spec:
  data:
    - secretKey: DATABASE_URL
      remoteRef:
        key: wso2-cloud/asgardeo/db-url      # path in secret store
    - secretKey: REDIS_URL
      remoteRef:
        key: wso2-cloud/shared/redis-url
    - secretKey: KAFKA_BROKERS
      remoteRef:
        key: shared/kafka/brokers
  refreshInterval: 1h
```

The developer then references the secret in the Workload:

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: Workload
metadata:
  name: payment-service-workload
  namespace: wso2-cloud
spec:
  owner:
    componentName: payment-service
    projectName: asgardeo
  containers:
    main:
      image: ghcr.io/wso2-cloud/payment-service:v1.2.0
      env:
        - key: DATABASE_URL
          valueFrom:
            secretRef:
              name: db-credentials
              key: DATABASE_URL
        - key: REDIS_URL
          valueFrom:
            secretRef:
              name: db-credentials
              key: REDIS_URL
        - key: KAFKA_BROKERS
          valueFrom:
            secretRef:
              name: db-credentials
              key: KAFKA_BROKERS
```

---

## 5. AWS Disaster Recovery Architecture

```mermaid
graph TB
    subgraph Primary["Primary Site"]
        direction TB

        subgraph PrimaryClusters["Kubernetes Clusters"]
            CP_Primary["Control Plane Cluster\n(active)"]
            DP_Primary["Data Plane Cluster\n(active)"]
        end

        subgraph PrimaryData["Primary Databases"]
            PG_Primary[("PostgreSQL\nPatroni HA")]
            Redis_Primary[("Redis\nCluster")]
            Kafka_Primary["Kafka\nKRaft"]
            Registry_Primary["Container\nRegistry"]
        end

        VPN["VPN / Direct Connect\nor Public TLS"]
    end

    subgraph AWS["AWS  (DR Region)"]
        direction TB
        R53["Route 53\nHealth-check DNS failover"]

        subgraph AWSManaged["AWS Managed Services"]
            RDS[("RDS PostgreSQL\nMulti-AZ\nread replica")]
            ElastiCache[("ElastiCache\nRedis\nreplication group")]
            MSK["Amazon MSK\n(Kafka)\nMirrorMaker2"]
            ECR["ECR\n(container images)"]
            S3[("S3\nVelero K8s backups\nWAL archival")]
        end

        subgraph AWSClusters["EKS Clusters (Standby)"]
            EKS_CP["EKS Control Plane\n(scaled to minimum,\nwarm standby)"]
            EKS_DP["EKS Data Plane\n(scaled to minimum,\nwarm standby)"]
        end
    end

    %% Replication flows
    PG_Primary -->|"streaming replication\n(WAL shipping)"| RDS
    PG_Primary -->|"WAL archival\n(point-in-time recovery)"| S3
    Redis_Primary -->|"Redis replication"| ElastiCache
    Kafka_Primary -->|"MirrorMaker2\n(async replication)"| MSK
    Registry_Primary -->|"image sync\n(scheduled)"| ECR
    PrimaryClusters -->|"Velero backup\n(every 15 min)"| S3

    %% Standby cluster wiring
    EKS_CP -.->|"promote on failover"| RDS
    EKS_CP -.->|"promote on failover"| ElastiCache
    EKS_CP -.->|"promote on failover"| MSK
    EKS_DP -.->|"promote on failover"| RDS
    EKS_DP -.->|"promote on failover"| ElastiCache
    EKS_DP -.->|"promote on failover"| MSK

    %% Network path
    PG_Primary -->|"secure tunnel"| VPN
    VPN --> RDS

    %% DNS failover
    R53 -->|"active"| Primary
    R53 -.->|"failover"| AWS

    classDef active fill:#d4edda,stroke:#28a745
    classDef standby fill:#fff3cd,stroke:#ffc107
    classDef managed fill:#cce5ff,stroke:#004085

    class CP_Primary,DP_Primary,PG_Primary,Redis_Primary,Kafka_Primary active
    class EKS_CP,EKS_DP standby
    class RDS,ElastiCache,MSK,ECR,S3 managed
```

**ASCII version (same diagram):**

```
  PRIMARY SITE                                      AWS DR REGION
  ──────────────────────────────────────            ──────────────────────────────────────

  Kubernetes Clusters (active)                      EKS Clusters (warm standby)
  ┌────────────────────────────────┐   Velero 15m   ┌────────────────────────────────────┐
  │  Control Plane  (active)       │ ─────────────► │  EKS Control Plane                 │
  │  Data Plane     (active)       │ ──► S3 backups │  (min capacity, auto-scales on DR) │
  └────────────────────────────────┘                └────────────────────────────────────┘

  Databases
  ┌────────────────────────────────┐  WAL streaming ┌────────────────────────────────────┐
  │  PostgreSQL HA  (Patroni)      │ ─────────────► │  RDS PostgreSQL  (Multi-AZ)        │
  │  3 nodes, primary + 2 standby  │  + S3 WAL arc  │  read replica → promote on DR      │
  └────────────────────────────────┘                └────────────────────────────────────┘

  ┌────────────────────────────────┐  async replica ┌────────────────────────────────────┐
  │  Redis Cluster  (Valkey)       │ ─────────────► │  ElastiCache Redis                 │
  │  3 primary + 3 replica nodes   │                │  replication group                 │
  └────────────────────────────────┘                └────────────────────────────────────┘

  ┌────────────────────────────────┐  MirrorMaker2  ┌────────────────────────────────────┐
  │  Apache Kafka   (KRaft)        │ ─────────────► │  Amazon MSK  (Kafka)               │
  │  3 brokers                     │  (async)       │  mirrors all org.* topics          │
  └────────────────────────────────┘                └────────────────────────────────────┘

  ┌────────────────────────────────┐  image sync    ┌────────────────────────────────────┐
  │  Container Registry            │ ─────────────► │  Amazon ECR                        │
  └────────────────────────────────┘  (scheduled)   └────────────────────────────────────┘

                                                      S3  ◄── WAL archive (point-in-time)
                                                          ◄── Velero backups (K8s state)
                                                          ◄── Container images (sync)

  ──────────────────────────────────────────────────────────────────────────────────────
  DNS FAILOVER  (Route 53 health check — polls /health every 10s)

  Normal:   api.choreo.example.com  ──────────────────────► PRIMARY SITE
  Failover: api.choreo.example.com  ──────────────────────► AWS EKS + RDS + MSK + ElastiCache

  Auto-triggers after 3 consecutive health-check failures (~30s).
  Can also be triggered manually via AWS Console or CLI.
  ──────────────────────────────────────────────────────────────────────────────────────

  FAILOVER SEQUENCE (after DNS flips to AWS)
  ┌─────────────────────────────────────────────────────────────────────────────────┐
  │  1. Promote RDS read replica to standalone primary     (~5 min)                │
  │  2. Promote ElastiCache replication group              (~2 min)                │
  │  3. Scale EKS node groups to full capacity             (~5 min)                │
  │  4. Restore K8s state from latest Velero backup        (~10 min)               │
  │  5. Update DB endpoint secrets in EKS                  (~1 min)                │
  │  6. Verify services healthy                            (~2 min)                │
  │                                                ─────────────────────────────── │
  │                                                Total estimated RTO:  ~25 min   │
  └─────────────────────────────────────────────────────────────────────────────────┘
```

### Replication strategy per service

| Service | Primary | DR (AWS) | Replication method | RPO | RTO |
|---|---|---|---|---|---|
| PostgreSQL | Patroni HA | RDS Multi-AZ + cross-region read replica | WAL streaming + S3 WAL archival | < 30s | < 15 min |
| Redis | Valkey cluster | ElastiCache replication group | Redis replication (async) | < 5s | < 5 min |
| Kafka | KRaft cluster | Amazon MSK | MirrorMaker2 (async) | < 10s | < 10 min |
| K8s state | Velero | S3 | Scheduled backup every 15 min | 15 min | < 30 min |
| Container images | Private registry | ECR | Scheduled sync | 1 hour | immediate |

**RPO** = Recovery Point Objective (how much data can be lost)
**RTO** = Recovery Time Objective (how long to restore service)

### Network connectivity to AWS

Primary → AWS replication traffic uses one of:
- **AWS Direct Connect** — dedicated line, lowest latency, recommended for production
- **AWS Site-to-Site VPN** — IPsec over internet, simpler setup
- **Public TLS endpoints** — RDS/MSK/ElastiCache public endpoints with TLS, simplest but higher latency

All replication traffic is encrypted in transit (TLS 1.3).

### EKS standby cluster sizing

The EKS standby clusters run with minimum node capacity to reduce cost. On failover, cluster
autoscaler expands them to full capacity. Expected time to scale: 3–5 minutes.

The standby clusters are pre-configured (Helm charts pre-installed, CRDs pre-loaded) but
scaled to 0 or minimum replicas. Failover is a matter of:
1. Promoting the RDS read replica to primary
2. Pointing DNS to AWS
3. Scaling EKS node groups up
4. Starting OpenChoreo pods (which pick up config from restored data)

---

## 6. Failover Runbook

### Detecting failure

Route 53 health checks monitor the primary site's API endpoint every 10 seconds. Three
consecutive failures (30s) trigger DNS failover automatically.

Manual trigger:
```bash
# Manually force DNS failover to AWS
aws route53 change-resource-record-sets \
  --hosted-zone-id <zone-id> \
  --change-batch '{"Changes":[{"Action":"UPSERT","ResourceRecordSet":{
    "Name":"api.choreo.example.com",
    "Type":"A",
    "AliasTarget":{"HostedZoneId":"<aws-zone>","DNSName":"<aws-lb>","EvaluateTargetHealth":false}
  }}]}'
```

### Step-by-step failover

```
1. VERIFY primary is unreachable (avoid split-brain)
   ─────────────────────────────────────────────────
   curl -f https://api.choreo.example.com/health || echo "PRIMARY DOWN"

2. PROMOTE RDS read replica to standalone primary
   ─────────────────────────────────────────────────
   aws rds promote-read-replica \
     --db-instance-identifier openchoreo-dr-replica

   # Wait for promotion (~5 min)
   aws rds wait db-instance-available \
     --db-instance-identifier openchoreo-dr-replica

3. PROMOTE ElastiCache (if replication group is not auto-failover)
   ─────────────────────────────────────────────────
   aws elasticache failover-replication-group \
     --replication-group-id openchoreo-redis-dr \
     --node-group-id 0001

4. SCALE UP EKS node groups
   ─────────────────────────────────────────────────
   aws eks update-nodegroup-config \
     --cluster-name openchoreo-cp-dr \
     --nodegroup-name control-plane-ng \
     --scaling-config minSize=2,maxSize=10,desiredSize=3

   aws eks update-nodegroup-config \
     --cluster-name openchoreo-dp-dr \
     --nodegroup-name data-plane-ng \
     --scaling-config minSize=2,maxSize=20,desiredSize=5

5. RESTORE K8s state from Velero backup
   ─────────────────────────────────────────────────
   velero restore create --from-backup <latest-backup> \
     --context <eks-cp-context>

6. UPDATE database endpoints in K8s secrets
   ─────────────────────────────────────────────────
   # Point OpenChoreo API to promoted RDS instance
   kubectl patch secret openchoreo-pg-credentials \
     --context <eks-cp-context> \
     -p '{"stringData":{"host":"<rds-promoted-endpoint>"}}'

7. FLIP DNS to AWS
   ─────────────────────────────────────────────────
   # Update Route53 to point to AWS load balancer
   # (or Route53 health check auto-flips this)

8. VERIFY services are healthy
   ─────────────────────────────────────────────────
   curl https://api.choreo.example.com/health
   kubectl get pods -n openchoreo-control-plane \
     --context <eks-cp-context>
```

---

## 7. Key Design Decisions

### Why PostgreSQL instead of SQLite for the control plane?

SQLite is embedded and stores data on a single pod's local disk. This means:
- No HA — if the pod restarts and the PVC is lost, all state is lost
- No replication — cannot be included in a DR strategy
- Single writer — cannot run multiple replicas of the API server

PostgreSQL with Patroni gives you HA with automatic failover, streaming replication to AWS,
point-in-time recovery, and the ability to run multiple read replicas.

### Why a shared PostgreSQL cluster instead of one database per service?

Running one PostgreSQL cluster for all tenants (with one database per org/project) is
operationally simpler and cheaper than running many clusters. PgBouncer provides the
connection pooling to keep the shared cluster healthy under many concurrent connections.

Tenant isolation is enforced by:
- Separate databases per organization (hard boundary — no cross-database queries by default)
- Separate PostgreSQL roles per organization with no access to other databases
- PgBouncer enforces which application role connects to which database

### Why keep Redis shared and scope by key prefix?

Redis Cluster shards data across nodes by key hash slot. Scoping by key prefix (`{org-name}:*`)
means all keys for one org consistently hash to the same slots, enabling multi-key operations
within an org while keeping tenants logically separated. ACLs enforce that service A's
credentials can only access its own prefix.

### Why Kafka topics are org-scoped

Kafka ACLs enforce topic-level access. An org-scoped naming convention
(`org.<org-name>.<project>.<topic>`) makes ACL management systematic — you can grant all
access to `org.wso2-cloud.*` without enumerating individual topics.

### Why MirrorMaker2 for Kafka DR (not just cluster replication)

Kafka's built-in replication is intra-cluster (between brokers in the same cluster). Cross-region
DR requires MirrorMaker2, which is a Kafka Connect cluster that reads from source topics and
writes to destination topics. MirrorMaker2 also handles consumer group offset translation,
so that consumers can resume at the right position after failover.

### Why warm standby EKS instead of hot standby?

A full hot standby (active-active or fully scaled passive) doubles infrastructure cost. For
most deployments, an RTO of 15–30 minutes with warm standby (nodes scaled down, configs
pre-loaded, autoscaler ready) is acceptable and significantly cheaper.

If your SLA requires < 5 minute RTO, run the EKS clusters at full capacity and use Route 53
active-active routing with health checks.
