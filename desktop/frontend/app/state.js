"use strict";

const $ = (id) => document.getElementById(id);

const cancellableStatuses = new Set(["queued", "running", "awaiting_approval", "ready", "paused", "waiting"]);

const statusTones = {
  queued: "blue",
  running: "blue",
  cancelling: "amber",
  awaiting_approval: "amber",
  paused: "amber",
  paused_login_required: "amber",
  paused_config_changed: "amber",
  waiting: "blue",
  ready: "blue",
  succeeded: "green",
  approved: "green",
  failed: "red",
  rejected: "red",
  expired: "red",
  interrupted: "red",
  pending: "amber",
  superseded: "neutral",
  changes_requested: "amber",
};

const transcriptKinds = new Set([
  "agent_message", "agent_tool_call", "agent_tool_result", "agent_file_change", "agent_usage", "agent_error",
]);

const stateKinds = new Set([
  "queued", "running", "cancelling", "awaiting_approval", "ready", "succeeded", "failed",
  "cancelled", "interrupted", "handled", "step_completed", "approval_approved", "approval_rejected",
  "approval_expired", "approval_cancelled", "approval_superseded", "approval_changes_requested",
  "config_published", "hub_paused", "hub_resumed",
]);

let currentSnapshot = null;
let currentUsage = null;
let currentTeam = null;
let currentConfigRevision = "";
let currentConfig = null;
let teamConfigLoaded = false;
let workflowsConfigLoaded = false;
let homeConfigChecked = false;
let teamDrawerState = null;
let workflowEditorState = null;
let workflowTemplateTrigger = null;
let pendingAuthorityPublish = null;
let pendingWorkflowAuthority = null;
let activeTab = "cockpit";
let usageByTask = {};
let filterProject = "";
let filterStatus = "";
let activeApproval = null;
let changesFormOpen = false;
let pendingRecoveryConfirm = null;
let pendingForceConfirm = false;
let selectedTaskId = null;
let submittedTaskId = null;
let shownTaskId = null;
let shownApprovalKey = null;
let shownFailureKey = "";
let shownStepsKey = "";
let quotaCountdownTimer = null;
let catalogKey = "";
let queueKey = "";
let recoveryKey = "";
let usageLoadedAt = 0;
let connectionError = null;
const taskEvents = new Map();
const maxTaskEvents = 1500;
const taskSteps = new Map();
const openTaskInputs = new Set();

// Pilot cockpit sources besides the snapshot: /providers and the /team roster.
let currentProviders = null;
let currentMembers = null;
let currentInbox = null;
let cockpitLoadedAt = 0;
let cockpitWindowHours = 6;
let cockpitTimer = null;
