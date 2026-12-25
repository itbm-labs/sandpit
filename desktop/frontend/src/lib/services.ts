// Short import paths for the generated bindings (make desktop-bindings).
// Screens import the services and the models from here.

export {
  AppService,
  ApprovalService,
  DisplayService,
  HistoryService,
  JobService,
  KitService,
  McpService,
  NetworkService,
  PrefsService,
  SandboxService,
  SecretService,
  SystemService,
  TaskService,
  TemplateService,
  TerminalService,
  UpdateService,
  UsageService,
} from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/services/index.ts";

export type * from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/services/models.ts";
export * as api from "../bindings/github.com/itbm-labs/sandpit/pkg/api/models.ts";
export type * as doctor from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/doctor/models.ts";
export type * as logs from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/logs/models.ts";
export type * as prefs from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/prefs/models.ts";
export type * as update from "../bindings/github.com/itbm-labs/sandpit/desktop/internal/update/models.ts";
