export type PlanStatus =
  | 'draft'
  | 'pending_approval'
  | 'blocked'
  | 'approved'
  | 'superseded'
  | 'rejected'
  | 'cancelled'
  | 'running'
  | 'succeeded'
  | 'halted'
  | 'failed'
  | 'resolved';

export interface CellKey {
  project: string;
  server: string;
}

export interface RunbookStep {
  name: string;
  run: string;
  timeout?: number;
  irreversible?: boolean;
}

export interface TargetSnapshot {
  server: string;
  os: string;
  dir: string;
  port?: number;
  service?: string;
  tags?: string[];
  precheck?: RunbookStep[];
  deploy: RunbookStep[];
  verify: RunbookStep[];
  rollback: RunbookStep[];
}

export interface Wave {
  index: number;
  name: string;
  targets: TargetSnapshot[];
  criteria: string;
}

export interface BasisItem {
  cell: CellKey;
  version: string;
  status: string;
  weakVerify: boolean;
  anomaly?: string;
  checkedAt: string;
}

export interface ArtifactMeta {
  url: string;
  sha256: string;
  size: number;
  source: string;
}

export interface IrreversibleItem {
  step: string;
  server?: string;
  failureHandling: string;
}

export interface DeviationItem {
  step: string;
  server?: string;
  reason: string;
}

export interface FailurePlan {
  stopAt: string;
  rollbackTo: string;
  untouchedCells?: string[];
  notes?: string;
}

export interface ImpactInfo {
  estimatedDuration: number;
  downtime: boolean;
  downtimeNote: string;
}

export interface PlanDiff {
  fromId: string;
  toId: string;
  changes: string[];
}

export interface PlanCardView {
  id: string;
  title: string;
  revision: number;
  parentId?: string;
  project: string;
  ref: string;
  version: string;
  status: PlanStatus;
  hash: string;
  shortHash: string;
  basis?: BasisItem[];
  waves?: Wave[];
  failurePlan: FailurePlan;
  risks?: string[];
  uncertainties?: string[];
  impact: ImpactInfo;
  deviations?: DeviationItem[];
  artifact?: ArtifactMeta;
  irreversible?: IrreversibleItem[];
  runbookDraft?: string;
  weakVerify: boolean;
  approvedBy?: string;
  approvedAt?: string;
  resolutionNote?: string;
  diff?: PlanDiff;
  createdAt: string;
  updatedAt: string;
}

export interface MatrixCell {
  project: string;
  server: string;
  os: string;
  accessType: string;
  dir: string;
  port?: number;
  service?: string;
  tags: string[];
  keepReleases: number;
  version: string;
  status: 'healthy' | 'unhealthy' | 'unreachable' | 'unknown' | string;
  weakVerify: boolean;
  diskUsedPct: number;
  serviceStatus: string;
  checkedAt?: string;
  error?: string;
}

export interface RunRecord {
  id: string;
  planId: string;
  project: string;
  status: string;
  phase: string;
  error?: string;
  startedAt: string;
  finishedAt?: string;
  durationMs: number;
}

export interface StepRecord {
  id: number;
  runId: string;
  planId: string;
  waveIndex: number;
  server: string;
  phase: string;
  stepName: string;
  command: string;
  deployStarted: boolean;
  status: string;
  exitCode: number;
  timedOut: boolean;
  output: string;
  verdict?: string;
  verdictReason?: string;
  durationMs: number;
  createdAt: string;
}

export interface ToolTraceEvent {
  toolName: string;
  summary: string;
  output: string;
  durationMs: number;
}

export interface ExecutorEvent {
  type: string;
  planId: string;
  runId?: string;
  project?: string;
  waveIndex?: number;
  server?: string;
  phase?: string;
  stepName?: string;
  status?: string;
  exitCode?: number;
  output?: string;
  message?: string;
  timestamp: string;
}

export type SuggestionStatus = 'open' | 'dismissed' | 'planned' | 'resolved';

export interface Suggestion {
  id: string;
  dedupeKey: string;
  kind: 'unreachable' | 'unhealthy' | 'disk_high' | 'version_drift' | 'old_releases' | string;
  project: string;
  server?: string;
  severity: 'error' | 'warning' | 'info' | string;
  title: string;
  detail: string;
  evidence: string[];
  status: SuggestionStatus;
  count: number;
  consecutiveOk: number;
  planId?: string;
  firstSeenAt: string;
  lastSeenAt: string;
  resolvedAt?: string;
  createdAt: string;
  updatedAt: string;
}
