# VKE (vMind Kubernetes Engine)

vMind Kubernetes Engine. An OpenStack control plane that provisions and operates managed [RKE2](https://docs.rke2.io/) clusters, including load balancing, block storage, and node autoscaling.

[![License](https://img.shields.io/github/license/vmindtech/vke)](https://github.com/vmindtech/vke/blob/main/LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/vmindtech/vke)](https://go.dev/)
[![CI](https://img.shields.io/github/actions/workflow/status/vmindtech/vke/test.yaml?label=tests)](https://github.com/vmindtech/vke/actions/workflows/test.yaml)

VKE is the API and worker you run next to an OpenStack cloud. A caller with a Keystone token asks for a cluster. VKE creates the OpenStack resources, bootstraps RKE2, and hands back a kubeconfig. Inside that cluster, Octavia, Cinder, and the node autoscaler are already wired, so application teams use ordinary Kubernetes objects.

## Contents

- [Features](#features)
- [How a cluster is built](#how-a-cluster-is-built)
- [Requirements](#requirements)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Run](#run)
- [API](#api)
- [Development](#development)
- [Project layout](#project-layout)
- [Related projects](#related-projects)
- [Contributing](#contributing)
- [License](#license)

## Features

- **Managed RKE2 clusters** on OpenStack, with three control-plane nodes and one or more worker node groups.
- **Asynchronous create and delete.** The API records the request and returns immediately. A worker finishes the job and can resume it after a crash.
- **Kubernetes API on Octavia.** Each cluster gets an Octavia load balancer, health monitors, and either a public floating IP or a private endpoint. DNS is published through Cloudflare.
- **Node groups** with flavor, Cinder disk size, labels, taints, and a minimum and maximum size.
- **Built-in Octavia integration for `Service` `type: LoadBalancer`.** See below.
- **Built-in Cinder integration** for node disks and persistent volumes. See below.
- **Built-in node autoscaling.** A HorizontalPodAutoscaler is enough to grow and shrink the worker pool. See below.
- **Kubeconfig and error history** for each cluster, keyed by the OpenStack project.

### LoadBalancer services open an Octavia load balancer

VKE installs [cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke) into every cluster during bootstrap (`CLOUD_PROVIDER_VKE_VERSION`). That provider speaks to Octavia with the cluster application credential.

After the cluster is active, this Service is enough:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: LoadBalancer
  selector:
    app: web
  ports:
    - port: 80
      targetPort: 8080
```

[cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke) creates the Octavia load balancer, listener, pool, and member set, and attaches a floating IP from `PUBLIC_NETWORK_ID`. Deleting the Service deletes that load balancer. No extra controller, Octavia CLI step, or cloud-config manifest is required from the cluster user.

This is separate from the load balancer VKE creates for the Kubernetes API itself. The API balancer is part of cluster provisioning. Service load balancers are created later, from inside the cluster, one per Service.

`LOADBALANCER_PROVIDER` selects the Octavia provider (for example `ovn`). The Keystone roles in `OPENSTACK_LOADBALANCER_ADMIN_ROLE` and `OPENSTACK_USER_OR_MEMBER_ROLE` are granted to the application credential so the provider can manage load balancers in the project.

### Cinder backs node disks and persistent volumes

Worker and control-plane root disks are Cinder volumes, created as Nova boot-from-volume devices. Worker size comes from `workerDiskSizeGB` on the create request. The same [cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke) release integrates the cluster with Cinder, so a PersistentVolumeClaim is fulfilled by a Cinder volume without installing a CSI driver yourself:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
spec:
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 20Gi
```

### Node autoscaling follows the HPA

VKE installs [cluster-autoscaler](https://github.com/vmindtech/autoscaler-vke) (`CLUSTER_AUTOSCALER_VERSION`) and binds it to each worker node group’s minimum and maximum size.

You do not run a second scaler and you do not call the VKE API when traffic changes. Set a HorizontalPodAutoscaler:

```yaml
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: web
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: web
  minReplicas: 2
  maxReplicas: 20
  metrics:
    - type: Resource
      resource:
        name: cpu
        target:
          type: Utilization
          averageUtilization: 70
```

The HPA adds pods. When those pods cannot be scheduled, [cluster-autoscaler](https://github.com/vmindtech/autoscaler-vke) creates worker nodes on OpenStack, up to `workerNodeGroupMaxSize`. When the extra pods are gone, it removes nodes down to `workerNodeGroupMinSize`. The same bounds apply to node groups created later. Pending pods from any source, including an HPA, are what move the node count.

## How a cluster is built

```mermaid
flowchart LR
  Client[API client] -->|X-Auth-Token| API[cmd/api]
  API --> MySQL[(MySQL)]
  API --> Queue[RabbitMQ]
  Queue --> Worker[cmd/worker]
  Worker --> MySQL
  Worker --> OpenStack[Nova Neutron Octavia Keystone Cinder]
  Worker --> DNS[Cloudflare]
  Worker --> Nodes[RKE2 nodes]
  Nodes --> OpenStack
```

1. The API checks the Keystone token against the project, creates the cluster's credentials (see [Credentials](#credentials)), stores the cluster, and publishes a `CLUSTER_CREATE` job. The HTTP response status is `CREATING`.
2. The worker walks a resumable state machine. Each step is idempotent.

   `INITIAL` → `LOADBALANCER` → `FLOATING_IP` → `SECURITY_GROUPS` → `SERVER_GROUPS` → `PORTS` → `COMPUTES` → `DNS` → `KUBECONFIG` → `COMPLETED`

3. The first control-plane node runs [vke-agent](https://github.com/vmindtech/vke-agent), which installs RKE2, [cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke), and [cluster-autoscaler](https://github.com/vmindtech/autoscaler-vke). Further control-plane and worker nodes join after the kubeconfig exists.
4. Delete follows the same pattern with a `CLUSTER_DELETE` job: load balancer, DNS, floating IP, nodes, security groups, then credentials.

The worker locks a job and refreshes that lock while the step runs. A dead worker’s lock expires after a few minutes and another worker retries the same step.

### Credentials

VKE keeps no standing credential for a customer project. Every credential is a Keystone application credential created with the caller's token, scoped to that one project, for one job:

| Credential | Created on | Lifetime | Where the secret lives |
| --- | --- | --- | --- |
| Provision | `POST /cluster` | `PROVISION_CREDENTIAL_TTL_HOURS` (Keystone `expires_at`) | Staged sealed in `cluster_secrets` while the create job runs, then deleted |
| In-cluster (cloud provider, autoscaler) | `POST /cluster` | Life of the cluster | Inside the cluster. VKE's staged copy is deleted when the create job ends |
| Delete | `DELETE /cluster/:id` | `DELETE_CREDENTIAL_TTL_HOURS` (Keystone `expires_at`) | Staged sealed in `cluster_secrets` while the delete job runs, then deleted |

- The delete request revokes the in-cluster and provision credentials with the caller's token as soon as the job is queued. Keystone only lets the owning user delete a credential, so a project member who did not create the cluster cannot revoke it; VKE logs that and holds no copy of the secret either way.
- A delete job retries inside the delete credential's lifetime. When it runs out, the job fails for good and the cluster's error list says so. Send `DELETE` again: it issues a new credential and the job resumes from the stored `delete_state`.
- Staged secrets, the RKE2 join tokens, and kubeconfigs of clusters without a kubeconfig public key are sealed with AES-GCM and bound to their cluster and purpose, so a value copied to another row does not open.
- `VKE_ENCRYPTION_KEY` is what those values are sealed with. VKE derives the AES-256 key from it with a single SHA-256 and accepts any non-empty value, so the protection is exactly as strong as that value is random. Generate it, for example with `openssl rand -base64 48`; do not choose it.
- There is no key rotation. With a different key VKE cannot open what it sealed before: nodes cannot be added to existing clusters, because their join token stays sealed; kubeconfigs of clusters without a public key cannot be served; and create and delete jobs that are running lose their staged credentials.
- The same key opens two things that only older builds wrote: the application credential secret they kept on the cluster row, and the caller's token inside delete jobs they queued. `migrate-legacy` needs the key as well and stops if it does not open the values already in the database.
- The worker deletes expired rows from `cluster_secrets` every few minutes. Expiry is also checked on every read.

### Node user data

A node learns how to join its cluster from VKE, not from its user data. Nova keeps user data for the life of the instance and its metadata service returns it to anything on the node that asks, which can include pods. VKE therefore writes as little there as it can, and no secret: no RKE2 join token, no application credential, no Keystone token. No setting changes that.

The user data of every node, the first control-plane node included, is the same short script with three values in it: the address of the VKE API (`VKE_API_ENDPOINT`), the vke-agent release to download (`VKE_AGENT_VERSION`), and a single-use bootstrap token. It does not say which cluster or project the node belongs to, what its role is, or which labels and taints it gets.

vke-agent calls `POST /api/v1/node/bootstrap` with the token before it does anything else on the node. The request names no cluster: VKE finds it from the token. The answer carries the join token and what the node is: its RKE2 role, the Kubernetes version, the cluster API address, its labels and taints. The first control-plane node is also told which cluster it registers and which component versions it installs, and receives the in-cluster credential; it gets its own Keystone token from that credential to push the kubeconfig. A joining node is told nothing about the cluster beyond the address it registers with.

The bootstrap token works once and expires after `NODE_BOOTSTRAP_TOKEN_TTL_MINUTES`, so the user data is worthless as soon as the node has started. VKE stores only the token's SHA-256, in `node_bootstrap_tokens`, next to what the node is to be told.

This needs five things:

- `VKE_AGENT_VERSION` has to point at a vke-agent release whose command line is `--vkeAPIEndpoint` and `--bootstrapToken` and nothing else. An older agent rejects that command line and the node never joins.
- A gateway in front of VKE that checks Keystone tokens has to let `POST /api/v1/node/bootstrap` through without one. The path is fixed; the route that carried the cluster UUID no longer exists.
- Every new node has to reach the VKE API (`VKE_API_ENDPOINT`).
- The first control-plane node and the components it installs have to reach Keystone at `IDENTITY_ENDPOINT`, the address VKE itself uses. There is no separate address for nodes.
- `VKE_API_ENDPOINT` and `IDENTITY_ENDPOINT` have to be `https` URLs, in test environments too. VKE does not create a node otherwise, and vke-agent refuses to send anything over plain `http`.

The join token stays in `/etc/rancher/rke2/config.yaml` on each node, and the in-cluster credential stays in the cluster's Helm chart values and secrets. Worker nodes join with the same token as control-plane nodes.

### Kubeconfig

The node agent pushes the kubeconfig to VKE (`POST /kubeconfig` at create, `PUT /kubeconfig/:cluster_id` when cluster-agent renews certificates), authenticated with the in-cluster credential. How VKE stores it depends on whether the cluster was created with a kubeconfig public key.

Only the cluster itself can store its kubeconfig. Both push routes require a token that Keystone issued from the cluster's own in-cluster credential. The token of a project member, and the credential of another cluster in the same project, are answered with `403`.

VKE does not store the pushed file either. It reads three values out of it: the cluster CA, the client certificate, and the client key. It checks that they parse, that the key belongs to the certificate, and that the certificate has not expired. Then it writes the kubeconfig itself, with one cluster, one user, and one context, and with the API server address taken from its own record of the cluster. A push that carries any other field, such as `exec`, `auth-provider`, a token, a proxy, `insecure-skip-tls-verify`, or a path to a file, is refused with `422`, and the reason is added to the cluster's error list. A kubeconfig stored by this build therefore cannot make `kubectl` run a program or talk to another server. Kubeconfigs stored by older builds are not rewritten; each is replaced the next time its cluster pushes.

**With `kubeconfigPublicKey` (recommended).** The create request carries an [age](https://age-encryption.org) public key. VKE encrypts every pushed kubeconfig to that key and stores only the result. It holds the public half alone, so it can never decrypt a kubeconfig, and neither can anyone who obtains the database or `VKE_ENCRYPTION_KEY`. The secret half is the cluster's own key: generate it on the client, show it once, and never send it to VKE.

```sh
# once, on the client
age-keygen -o cluster-identity.txt        # prints "Public key: age1..."; pass that as kubeconfigPublicKey

# whenever a kubeconfig is needed
curl -sS -H "X-Auth-Token: $TOKEN" "$VKE/api/v1/kubeconfig/$CLUSTER_ID" -o kubeconfig.age
age -d -i cluster-identity.txt kubeconfig.age > kubeconfig
```

The download is an armored age file (`X-Kubeconfig-Encryption: age`, filename `<cluster_id>.age`). If the identity file is lost, the stored copy cannot be opened; the kubeconfig is still on the control-plane nodes (`/etc/rancher/rke2/rke2.yaml`), reachable with the cluster's SSH keypair. Set `KUBECONFIG_REQUIRE_PUBLIC_KEY` to `true` to reject create requests without a key.

VKE encrypts when the push arrives, so the plain kubeconfig passes through the API process for that moment. A public key already stored for a cluster is trusted as is: someone who can write to the database could replace it and receive the next pushed kubeconfig.

**Without a key.** The kubeconfig is sealed with VKE's own key and served as the kubeconfig itself. VKE can read such a copy, and so can anyone who obtains both the database and `VKE_ENCRYPTION_KEY`.

VKE never removes a stored kubeconfig on its own; each push replaces the previous one. The copies VKE can read (clusters without a key, and plain-text rows written by older builds) stay in the `kubeconfigs` table until an operator deletes them.

## Requirements

- Go 1.26.11 or newer, to build from source
- MySQL 8
- RabbitMQ
- An OpenStack project that can use Nova, Neutron, Octavia, Keystone, and Cinder
- A Glance image referenced by `IMAGE_REF`, and a Nova key pair the nodes can use
- A Cloudflare zone for the cluster API DNS name
- Network access from VKE to the OpenStack endpoints, and from every new node back to the VKE API (`VKE_API_ENDPOINT`) and to Keystone (`IDENTITY_ENDPOINT`), over HTTPS

Logstash is optional. With `LOGSTASH_HOST` empty, logs go to the process stdout as JSON.

## Quick start

```sh
git clone https://github.com/vmindtech/vke.git
cd vke
cp config.example.json config-development.json
```

Edit `config-development.json`. Files named `config-*.json` are gitignored. Point `MYSQL_URL` and `RABBITMQ_URL` at your local services, and fill the OpenStack, Cloudflare, and image values. `VKE_ENCRYPTION_KEY` seals the short-lived credentials, kubeconfigs, and join tokens VKE stores. Generate it once and keep it stable for the life of the database.

Create the database, then build its schema with the migrations in `migrations/`. They start from an empty database and record the version they reach:

```sh
mysql -h 127.0.0.1 -u vke -p -e 'CREATE DATABASE IF NOT EXISTS vke CHARACTER SET utf8mb4;'
make migrate-up DATABASE_URL='mysql://vke:password@tcp(host.docker.internal:3306)/vke?charset=utf8mb4&parseTime=true&loc=UTC'
```

`make migrate-up` runs the migrate tool in a container, so `DATABASE_URL` names MySQL as that container reaches it: `host.docker.internal` is the machine itself under Docker Desktop, and `127.0.0.1` would be the container. The same command upgrades an existing database, applying only the migrations above the recorded version.

A database created from `scripts/vke.sql`, the schema file earlier releases shipped, has no such record. If that file already had the `jobs` table and the `create_state` and `cluster_subdomain_hash` columns, `migrate-up` stops at migration `0002` on a duplicate column; the failed statement changes nothing. Set the record to what the database already has and run it again:

```sh
make migrate-force VERSION=4 DATABASE_URL='<the same URL>'
make migrate-up DATABASE_URL='<the same URL>'
```

`migrate-force` runs no migration, it only sets the record: use it with the version the database really has.

When upgrading from a build that kept application credential secrets on the `clusters` table, roll out in this order: migrations, then the worker, then the API. Set `VKE_AGENT_VERSION` to a vke-agent release that takes only `--vkeAPIEndpoint` and `--bootstrapToken` in the same rollout, and move the gateway's exception to `POST /api/v1/node/bootstrap`: this build writes nothing about the cluster or the node into user data, and an older agent cannot join with it. Do not create clusters or add nodes while the rollout is in progress: a node whose server was requested by the older build cannot redeem its token at the newer one. An older worker cannot run the jobs a newer API enqueues, while a newer worker still finishes jobs that an older API enqueued. Clusters and kubeconfigs that already exist keep working. The upgrade does not clean up what older builds stored: join tokens in plain text, kubeconfigs VKE can read, and an application credential secret on each cluster row. The `migrate-legacy` command (`cmd/migrate-legacy`) converts them: run it without flags for a report of what it would change, and with `-apply` to write. It changes only what VKE stores, not the user data Nova keeps for nodes that already exist.

Start the API and the worker in two terminals:

```sh
export golang_env=development
go run ./cmd/api
```

```sh
export golang_env=development
go run ./cmd/worker
```

Check the process:

```sh
curl -s localhost/api/v1
curl -s localhost/readiness
```

`/api/v1` returns the app name, environment, and version. `/readiness` reports whether MySQL answers. `/liveness` reports whether the process is still serving.

Create a cluster with a Keystone token for `projectId`:

```sh
curl -s -X POST localhost/api/v1/cluster \
  -H 'Content-Type: application/json' \
  -H 'X-Auth-Token: <keystone-token>' \
  -H 'Idempotency-Key: create-web-1' \
  -d '{
    "clusterName": "web",
    "projectId": "<openstack-project-uuid>",
    "kubernetesVersion": "v1.31.4+rke2r1",
    "nodeKeyPairName": "vke",
    "clusterApiAccess": "public",
    "subnetIds": ["<subnet-uuid>"],
    "workerNodeGroupMinSize": 1,
    "workerNodeGroupMaxSize": 5,
    "workerInstanceFlavorUUID": "<flavor-uuid>",
    "masterInstanceFlavorUUID": "<flavor-uuid>",
    "workerDiskSizeGB": 50,
    "allowedCIDRs": ["10.0.0.0/8"],
    "kubeconfigPublicKey": "<age1... public key>"
  }'
```

`kubeconfigPublicKey` is optional unless `KUBECONFIG_REQUIRE_PUBLIC_KEY` is set; see [Kubeconfig](#kubeconfig) for what it changes. The response repeats the key that was stored as `kubeconfig_public_key`, and so does `GET /api/v1/cluster/<cluster_uuid>?details=true`. A client that sent a key should check that it comes back: if it is missing, the cluster was created without it (for example by an older build that does not know the field) and its kubeconfig is readable by VKE.

`kubernetesVersion` has to be shaped like a version (`v1.37.1+rke2r1`: letters, digits, `.`, `+`, `-`, `_`). It is handed to every node of the cluster, so anything else is refused, at create and at update. Node group labels and taints are refused if they contain a line break or a control character.

The response carries `cluster_uuid` and `job_uuid` under `data`, with `cluster_status` set to `CREATING`. Poll `GET /api/v1/cluster/<cluster_uuid>` until `clusterStatus` is `Active`. While the worker runs, that field stays `Creating`. A failed step sets it to `Error`, and the message is available at `GET /api/v1/cluster/<cluster_uuid>/errors`. Then fetch the kubeconfig from `GET /api/v1/kubeconfig/<cluster_uuid>`. Repeating the create with the same `Idempotency-Key` returns the in-flight cluster instead of starting a second one.

`clusterApiAccess` is `public` or `private`. `public` allocates a floating IP and a DNS name. `private` keeps the API on the project network.

## Configuration

VKE reads `config-${golang_env}.json` from the working directory. Set `GO_VAULT_PATH` to load that file from another directory. The sample is [`config.example.json`](config.example.json).

| Key | Purpose |
| --- | --- |
| `APP_NAME`, `PORT`, `ENV`, `VERSION` | Process identity. `PORT` is the API listen port. `ENV=production` marks the production environment. |
| `VKE_API_ENDPOINT` | Public URL of this API with the `/api/v1` prefix, `https` only, for example `https://vke.example.com/api/v1`. Every new node calls `<VKE_API_ENDPOINT>/node/bootstrap` to redeem its bootstrap token, and the components installed in a cluster call the other routes below it. |
| `MYSQL_URL` | Go MySQL DSN. |
| `RABBITMQ_URL`, `RABBITMQ_QUEUE` | Job broker. The queue name defaults in deployments to `vke.jobs`. Both must be set or create and delete return HTTP 503. |
| `WORKER_CONCURRENCY` | Parallel jobs per worker process. Default 8, capped at 64. |
| `VKE_ENCRYPTION_KEY` | Secret used to seal staged credentials, kubeconfigs, and join tokens in MySQL. Required. Generate it and never change it; see [Credentials](#credentials). |
| `PROVISION_CREDENTIAL_TTL_HOURS` | Lifetime of the credential the worker creates a cluster with. Must cover a whole create job including retries. Default 6. |
| `DELETE_CREDENTIAL_TTL_HOURS` | Lifetime of the credential the worker deletes a cluster with, which is also how long a delete job can keep retrying. Default 48. |
| `KUBECONFIG_REQUIRE_PUBLIC_KEY` | `true` rejects create requests without `kubeconfigPublicKey`, so VKE never stores a kubeconfig it could read for a new cluster. Default `false`. |
| `NODE_BOOTSTRAP_TOKEN_TTL_MINUTES` | How long a new node has to redeem its bootstrap token, counted from the moment VKE requests the server. Default 30. See [Node user data](#node-user-data). |
| `IDENTITY_ENDPOINT` | Keystone, without the `/v3` suffix, `https` only. It is the one OpenStack address in the configuration. VKE checks tokens there with `X-Auth-Token` and finds Nova, Neutron, Octavia and Cinder in its service catalog. The first control-plane node of a cluster is given the same address as its cloud auth URL, so it has to be reachable from cluster nodes as well as from VKE. See [OpenStack endpoints](#openstack-endpoints). |
| `OPENSTACK_ENDPOINT_INTERFACE` | Which endpoint of each service VKE takes from the catalog: `public`, `internal` or `admin`. Default `public`. |
| `OPENSTACK_REGION` | Region whose endpoints VKE takes. Needed only when the catalog lists a service in more than one region. |
| `NOVA_MICRO_VERSION` | Sent on compute calls. |
| `LOADBALANCER_PROVIDER` | Octavia provider of the API balancer and of in-cluster Service load balancers. |
| `PUBLIC_NETWORK_ID` | External network for API and Service floating IPs. |
| `IMAGE_REF` | Glance image used for every node. |
| `CLOUDFLARE_AUTH_TOKEN`, `CLOUDFLARE_ZONE_ID`, `CLOUDFLARE_DOMAIN` | DNS name of the cluster API. |
| `OPENSTACK_LOADBALANCER_ADMIN_ROLE`, `OPENSTACK_USER_OR_MEMBER_ROLE` | Roles placed on the application credentials VKE creates for a cluster. `OPENSTACK_USER_OR_MEMBER_ROLE` is also the role every API caller must hold in the cluster's project; it is required, and the API refuses all tokens while it is unset. |
| `VKE_AGENT_VERSION`, `CLUSTER_AGENT_VERSION` | [vke-agent](https://github.com/vmindtech/vke-agent) and the cluster agent installed by the bootstrap script. vke-agent has to be a release that takes only `--vkeAPIEndpoint` and `--bootstrapToken`. |
| `CLOUD_PROVIDER_VKE_VERSION` | [cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke), the in-cluster Octavia and Cinder provider. |
| `CLUSTER_AUTOSCALER_VERSION` | [autoscaler-vke](https://github.com/vmindtech/autoscaler-vke), the in-cluster node autoscaler. |
| `LOGSTASH_HOST`, `LOGSTASH_PORT` | Optional UDP log shipping. Leave host empty or port `0` to log JSON to stdout. |

### OpenStack endpoints

Keystone is the only OpenStack service whose address is in the configuration. Before VKE calls Nova, Neutron, Octavia or Cinder it reads the service catalog of the token it is acting with and uses the endpoint listed for the service type, on the interface named by `OPENSTACK_ENDPOINT_INTERFACE`. The catalog comes with Keystone's answer when the token validates itself (`GET /v3/auth/tokens`), the request VKE makes to check every token. A gateway in front of Keystone has to route two paths for VKE: `/v3/auth/tokens` and `/v3/users/<id>/application_credentials`.

| Service | Catalog type |
| --- | --- |
| Nova | `compute` |
| Neutron | `network` |
| Octavia | `load-balancer` |
| Cinder | `block-storage`, or its aliases `volumev3`, `block-store`, `volumev2` and `volume`, in that order |

- No setting puts a fixed address in place of a catalog entry. `COMPUTE_ENDPOINT`, `NETWORK_ENDPOINT`, `LOAD_BALANCER_ENDPOINT` and `BLOCK_STORAGE_ENDPOINT` are no longer read, so remove them from an existing configuration.
- The catalog has to list each of the four services on the chosen interface. A call to a service that is not listed fails, and the log names the type that is missing.
- When the catalog lists a service in more than one region, set `OPENSTACK_REGION`. VKE does not pick one.
- When `IDENTITY_ENDPOINT` is `https`, the endpoints in the catalog have to be `https` too. VKE sends the caller's token to them and refuses one that is not.
- The API version in the catalog URL of Nova, Neutron or Octavia is ignored, because VKE's requests name the version themselves (`v2.1`, `v2.0`, `v2`). Cinder's URL is used as listed, project ID included.
- A catalog answer is kept for five minutes per token. If Keystone cannot be reached after that, the last answer is used for up to an hour.

## Run

### Local

Development reload for the API, with [Air](https://github.com/air-verse/air):

```sh
export golang_env=development
air -c .air.toml
```

Air rebuilds `cmd/api` only. Keep a worker running with `go run ./cmd/worker`.

### Docker

The API image listens on port 80. The worker image has no published port. Both need the config file, MySQL, and RabbitMQ. The worker also needs `scripts/rke2-init-sh.tpl`, which the image already contains. Both images are built `FROM scratch`: each holds its binary, the locale files, the bootstrap template and a CA bundle, with no shell or other program, so `docker exec` has nothing to run there.

```sh
docker build -t vke-api -f Dockerfile .
docker build -t vke-worker -f Dockerfile.worker .

docker run --name vke-api \
  -e golang_env=production \
  -v "$PWD/config-production.json:/config-production.json:ro" \
  -p 8080:80 \
  vke-api

docker run --name vke-worker \
  -e golang_env=production \
  -v "$PWD/config-production.json:/config-production.json:ro" \
  vke-worker
```

Release images are published as `vmindtech/vke-application` on Docker Hub. There is no browser UI. Use the HTTP API.

## API

All cluster routes are under `/api/v1`. Send the OpenStack token in the `X-Auth-Token` header; the node bootstrap route is the one exception. Successful bodies use `{ "data": ... }`. Failures use `{ "error": { "code", "message", "cluster_uuid", "project_uuid" } }`.

Every cluster, kubeconfig and node group route requires a token of a project member; node bootstrap, which takes the node's single-use token instead, is the only exception. On each call VKE asks Keystone to validate the token and accepts it only if it is scoped to the project that owns the cluster (for create and list, the project named in the request) and carries the role set in `OPENSTACK_USER_OR_MEMBER_ROLE` for that project. Tokens of cloud administrators scoped to another project, domain-scoped, system-scoped and unscoped tokens, and read-only project users are refused. This applies to application credential tokens as well, including the per-cluster credential the in-cluster components use. The two kubeconfig push routes ask for more: the token must come from the cluster's own in-cluster credential (see [Kubeconfig](#kubeconfig)).

| Status | Meaning |
| --- | --- |
| `401` | No token was sent, or Keystone does not accept it (invalid, expired, or revoked). |
| `403` | The token is valid but not scoped to the cluster's project, or its user lacks the member role there. On a kubeconfig push: the token is a project member's but was not issued from the cluster's own credential. |

A node group or node ID that does not belong to the cluster in the URL is refused, as is deleting an instance that is not a member of the named node group.

| Method | Path | Action |
| --- | --- | --- |
| `GET` | `/api/v1` | Service metadata |
| `POST` | `/api/v1/cluster` | Create a cluster and enqueue `CLUSTER_CREATE` |
| `GET` | `/api/v1/cluster/:cluster_id` | Cluster status. `?details=true` adds load balancer, node groups, and subnets |
| `GET` | `/api/v1/cluster/project/:project_id` | Clusters in a project |
| `PUT` | `/api/v1/cluster/:cluster_id` | Update stored cluster fields |
| `DELETE` | `/api/v1/cluster/:cluster_id` | Issue the delete credential and enqueue `CLUSTER_DELETE`. Safe to repeat |
| `GET` | `/api/v1/kubeconfig/:cluster_id` | Download kubeconfig: an age file when the cluster has a kubeconfig public key, otherwise the kubeconfig itself |
| `POST` | `/api/v1/kubeconfig` | Called by vke-agent on the first control-plane node. Stores the cluster's kubeconfig. Accepts only the cluster's own credential |
| `PUT` | `/api/v1/kubeconfig/:cluster_id` | Called by cluster-agent after a certificate renewal. Replaces the stored kubeconfig. Accepts only the cluster's own credential |
| `GET` | `/api/v1/cluster/:cluster_id/errors` | Provisioning and runtime errors |
| `GET` | `/api/v1/cluster/:cluster_id/flavors` | Flavors recorded for the cluster |
| `GET` | `/api/v1/cluster/:cluster_id/nodegroups` | List node groups |
| `POST` | `/api/v1/cluster/:cluster_id/nodegroups` | Add a worker node group |
| `GET` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id` | One node group |
| `PUT` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id` | Change min and max size |
| `DELETE` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id` | Delete a node group |
| `GET` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id/nodes` | Instances in the group |
| `PUT` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id/nodes/add` | Add a node |
| `DELETE` | `/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id/nodes/:id` | Delete a node |
| `POST` | `/api/v1/node/bootstrap` | Called by vke-agent on a starting node. Trades the single-use token in `X-Bootstrap-Token` for everything the node needs to join. The token names the cluster; the request does not |
| `GET` | `/liveness` | Process is up |
| `GET` | `/readiness` | MySQL is reachable |

Create accepts camelCase or snake_case field names. `Idempotency-Key` makes retries safe.

## Development

```sh
make test-unit          # go test ./... -race
make lint               # golangci-lint run
make generate-mock-all  # regenerate mocks; CI fails if they drift
```

CI on pull requests and pushes to `main` runs `go build`, `go vet`, mock freshness,
and the race-enabled test suite with randomized order, disabled test caching, and a
10-minute timeout per package. To reproduce a failed order, use the `-test.shuffle`
seed from the test output with `go test -shuffle=<seed>`.

The `test-results` artifact retains JSON test events, stderr logs, and the coverage
profile for 14 days, including failed runs. Coverage is collected for inspection;
there is no minimum coverage gate or custom test summary.

The `Go vulnerability scan` job is currently commented out pending dependency
and toolchain remediation in a separate security PR. It is not an active CI check;
existing findings remain unresolved. When re-enabled, it runs `govulncheck`
v1.1.4 with Go 1.23 and retains its report for 14 days. Review the scanner pin
when upgrading the build toolchain.

Node user-data is rendered from `scripts/rke2-init-sh.tpl`. Changing agent flags means changing that template and `GenerateUserDataFromTemplate` together.

### Dependency security checks

The separate `VKE Security` workflow runs `govulncheck` v1.9.0 with Go 1.26.11
and fails on reachable known vulnerabilities. It retains the text report for 14 days,
including failed runs. The scan covers Go dependencies and the standard library.
The release images are built from scratch and contain no OS packages; their CA
bundle comes from the Go build image.

The `RabbitMQ integration` job uses a disposable RabbitMQ broker to verify JSON
publishing, consumption, acknowledgements, redelivery, and delayed retries. To run
it locally against a disposable broker, set `VKE_TEST_RABBITMQ_URL` to its localhost
AMQP URL and run `go test -tags integration ./pkg/queue -race -count=1 -timeout=1m`.
The test skips when that variable is absent and rejects non-local brokers.

Handler regression tests check that invalid form slice indexes return errors
without panicking and that cluster update request parsing remains compatible.
These dependency checks do not replace staging validation against real OpenStack
endpoints or production TLS configurations.

## Project layout

```
cmd/api/            HTTP server
cmd/worker/         RabbitMQ consumer and job runner
cmd/migrate-legacy/ One-off migration of clusters created by older builds
internal/handler/   Request decoding and HTTP status mapping
internal/service/   Cluster state machine, OpenStack clients
internal/repository/ MySQL access
config/             JSON config loader
migrations/         Database schema: the baseline and every change since
scripts/rke2-init-sh.tpl
pkg/                Logging, MySQL, RabbitMQ, health checks
```

## Related projects

These repositories are installed into every cluster by [vke-agent](https://github.com/vmindtech/vke-agent). Versions are pinned in the VKE config.

| Project | Role |
| --- | --- |
| [vke-agent](https://github.com/vmindtech/vke-agent) | Node bootstrap. Installs RKE2, then the cloud provider, Cinder storage, and the autoscaler. |
| [cloud-provider-vke](https://github.com/vmindtech/cloud-provider-vke) | OpenStack cloud provider. `Service` `type: LoadBalancer` becomes an Octavia load balancer. Persistent volumes are Cinder volumes. |
| [autoscaler-vke](https://github.com/vmindtech/autoscaler-vke) | Cluster autoscaler. Adds and removes worker nodes between the node group minimum and maximum when pods are pending. |

## Contributing

Open an issue or a pull request against `main`. Keep changes focused, and run `make test-unit` before pushing. New cluster behavior belongs in the worker state machine, with an idempotent step and a test next to the existing `internal/service/cluster_*_test.go` files.

Report security issues through [GitHub security advisories](https://github.com/vmindtech/vke/security/advisories/new) rather than a public issue. Do not commit `config-*.json`, tokens, or cloud endpoints.

## License

Apache License 2.0. See [LICENSE](LICENSE).
