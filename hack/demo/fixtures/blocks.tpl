{{/* Shared blocks for the demo fixtures. Call with dict "key" value ... */}}

{{define "namespace"}}
---
apiVersion: v1
kind: Namespace
metadata:
  name: {{.}}
{{end}}

{{/* operator: version node (the node's loopback IP, one per fixture) */}}
{{define "operator"}}
---
apiVersion: v1
kind: Node
metadata:
  name: node-1
  labels:
    kubernetes.io/hostname: node-1
status:
  addresses:
    - type: InternalIP
      address: {{.node}}
  daemonEndpoints:
    kubeletEndpoint:
      Port: 10250
---
apiVersion: v1
kind: Namespace
metadata:
  name: cnpg-system
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cnpg-controller-manager
  namespace: cnpg-system
  labels:
    app.kubernetes.io/name: cloudnative-pg
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: cloudnative-pg
  template:
    metadata:
      labels:
        app.kubernetes.io/name: cloudnative-pg
    spec:
      containers:
        - name: manager
          image: ghcr.io/cloudnative-pg/cloudnative-pg:{{.version}}
{{end}}

{{/* cluster: ns name net (third octet of its pod IPs, 10.244.net.N) instances ready pg phase primary store (object store, "" for none) failed (instance number not ready, 0 for none) storage */}}
{{define "cluster"}}
---
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: {{.name}}
  namespace: {{.ns}}
spec:
  instances: {{.instances}}
  imageName: ghcr.io/cloudnative-pg/postgresql:{{.pg}}
  primaryUpdateStrategy: unsupervised
  primaryUpdateMethod: switchover
  storage:
    size: {{.storage}}
    storageClass: premium-rwo
{{- if gt .instances 1}}
  walStorage:
    size: 10Gi
    storageClass: premium-rwo
{{- end}}
  postgresql:
    parameters:
      max_connections: "200"
      shared_buffers: 1GB
      work_mem: 8MB
      log_min_duration_statement: 500ms
  resources:
    requests:
      cpu: "1"
      memory: 4Gi
    limits:
      memory: 4Gi
  bootstrap:
    initdb:
      database: app
      owner: app
{{- if .store}}
  plugins:
    - name: barman-cloud.cloudnative-pg.io
      isWALArchiver: true
      parameters:
        barmanObjectName: {{.store}}
{{- end}}
status:
  phase: {{.phase}}
  instances: {{.instances}}
  readyInstances: {{.ready}}
  currentPrimary: {{.name}}-{{.primary}}
  targetPrimary: {{.name}}-{{.primary}}
  timelineID: {{.primary}}
  image: ghcr.io/cloudnative-pg/postgresql:{{.pg}}
  writeService: {{.name}}-rw
  readService: {{.name}}-r
  instanceNames:
{{- range seq .instances}}
    - {{$.name}}-{{.}}
{{- end}}
  instancesStatus:
    healthy:
{{- range seq .instances}}{{if ne . $.failed}}
      - {{$.name}}-{{.}}
{{- end}}{{end}}
{{- if .failed}}
    failed:
      - {{.name}}-{{.failed}}
{{- end}}
  instancesReportedState:
{{- range seq .instances}}
    {{$.name}}-{{.}}:
      isPrimary: {{eq . $.primary}}
      timeLineID: {{$.primary}}
      ip: 10.244.{{$.net}}.{{.}}
{{- end}}
{{- if .store}}
  firstRecoverabilityPoint: {{ago "168h"}}
  lastSuccessfulBackup: {{ago .backupAgo}}
{{- end}}
  certificates:
    expirations:
      {{.name}}-ca: {{in "2100h"}}
      {{.name}}-replication: {{in "2100h"}}
      {{.name}}-server: {{in .certIn}}
  conditions:
    - type: Ready
      status: "{{if eq .ready .instances}}True{{else}}False{{end}}"
      reason: {{if eq .ready .instances}}ClusterIsReady{{else}}ClusterIsNotReady{{end}}
      message: {{if eq .ready .instances}}Cluster is Ready{{else}}Cluster Is Not Ready{{end}}
      lastTransitionTime: {{ago "50h"}}
{{- if .store}}
    - type: ContinuousArchiving
      status: "True"
      reason: ContinuousArchivingSuccess
      message: Continuous archiving is working
      lastTransitionTime: {{ago "160h"}}
    - type: LastBackupSucceeded
      status: "True"
      reason: LastBackupSucceeded
      message: Backup was successful
      lastTransitionTime: {{ago .backupAgo}}
{{- end}}
---
apiVersion: v1
kind: Secret
metadata:
  name: {{.name}}-app
  namespace: {{.ns}}
  labels:
    cnpg.io/cluster: {{.name}}
type: kubernetes.io/basic-auth
stringData:
  username: app
  password: Zq8tW3vRk2pLx9Ns
  dbname: app
  host: {{.name}}-rw
  port: "5432"
  uri: postgresql://app:Zq8tW3vRk2pLx9Ns@{{.name}}-rw.{{.ns}}:5432/app
{{- range seq .instances}}
---
apiVersion: v1
kind: Pod
metadata:
  name: {{$.name}}-{{.}}
  namespace: {{$.ns}}
  labels:
    cnpg.io/cluster: {{$.name}}
    cnpg.io/instanceName: {{$.name}}-{{.}}
    cnpg.io/podRole: instance
    cnpg.io/instanceRole: {{if eq . $.primary}}primary{{else}}replica{{end}}
spec:
  nodeName: node-1
  containers:
    - name: postgres
      image: ghcr.io/cloudnative-pg/postgresql:{{$.pg}}
status:
  phase: Running
  podIP: 10.244.{{$.net}}.{{.}}
  conditions:
    - type: Ready
      status: "{{if eq . $.failed}}False{{else}}True{{end}}"
  containerStatuses:
    - name: postgres
      image: ghcr.io/cloudnative-pg/postgresql:{{$.pg}}
      imageID: ""
      ready: {{ne . $.failed}}
      restartCount: {{if eq . $.failed}}4{{else}}0{{end}}
      state:
        running:
          startedAt: {{ago "50h"}}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: {{$.name}}-{{.}}
  namespace: {{$.ns}}
  labels:
    cnpg.io/cluster: {{$.name}}
    cnpg.io/instanceName: {{$.name}}-{{.}}
    cnpg.io/pvcRole: PG_DATA
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: premium-rwo
  resources:
    requests:
      storage: {{$.storage}}
{{- end}}
{{end}}

{{/* backup: ns cluster name ago took phase store */}}
{{define "backup"}}
---
apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata:
  name: {{.name}}
  namespace: {{.ns}}
  labels:
    cnpg.io/cluster: {{.cluster}}
spec:
  cluster:
    name: {{.cluster}}
  method: plugin
  pluginConfiguration:
    name: barman-cloud.cloudnative-pg.io
status:
  phase: {{.phase}}
  method: plugin
  startedAt: {{ago .ago}}
{{- if eq .phase "completed"}}
  stoppedAt: {{ago .stopped}}
  backupId: {{.id}}
  serverName: {{.cluster}}
  destinationPath: s3://acme-pg-backups/{{.cluster}}
  beginWal: 00000001000000A2000000{{.wal}}
  endWal: 00000001000000A2000000{{.wal}}
{{- else}}
  error: "rpc error: code = Unknown desc = upload failed: AccessDenied: s3://acme-pg-backups/{{.cluster}}"
{{- end}}
{{end}}

{{/* event on a cluster: ns cluster type reason message ago count */}}
{{define "event"}}
---
apiVersion: v1
kind: Event
metadata:
  name: {{.cluster}}.evt{{.n}}
  namespace: {{.ns}}
involvedObject:
  apiVersion: postgresql.cnpg.io/v1
  kind: Cluster
  name: {{.cluster}}
  namespace: {{.ns}}
type: {{.type}}
reason: {{.reason}}
message: "{{.message}}"
count: {{.count}}
firstTimestamp: {{ago .ago}}
lastTimestamp: {{ago .ago}}
source:
  component: cloudnative-pg
{{end}}

{{/* objectstore: ns name servers (list of server names = cluster names) */}}
{{define "objectstore"}}
---
apiVersion: barmancloud.cnpg.io/v1
kind: ObjectStore
metadata:
  name: {{.name}}
  namespace: {{.ns}}
spec:
  retentionPolicy: 30d
  configuration:
    destinationPath: s3://acme-pg-backups/
    s3Credentials:
      inheritFromIAMRole: true
status:
  serverRecoveryWindow:
{{- range .servers}}
    {{.}}:
      firstRecoverabilityPoint: {{ago "168h"}}
{{- end}}
{{end}}
