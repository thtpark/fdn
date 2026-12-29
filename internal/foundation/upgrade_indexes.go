package foundation

// SQL17. Shared/global scopes use the empty index key. Every single-worker
// check can look up just that key and the worker ID, independent of how many
// unrelated claims, expired permits or completed upgrades are retained.
const maintenanceScope = `CASE WHEN json_array_length(value,'$.proposals')=1
 AND json_extract(value,'$.proposals[0].challenge.role')='agent'
 AND json_array_length(value,'$.paused_modes')<=1
 AND COALESCE(json_extract(value,'$.paused_modes[0].agent_id'),json_extract(value,'$.proposals[0].challenge.target_id'))=json_extract(value,'$.proposals[0].challenge.target_id')
 THEN json_extract(value,'$.proposals[0].challenge.target_id') ELSE '' END`
const permitScope = `CASE WHEN json_extract(value,'$.proposal.challenge.role')='agent'
 THEN json_extract(value,'$.proposal.challenge.target_id') ELSE '' END`
const executingScope = `CASE WHEN json_extract(data,'$.request.action.upgrade.proposal.challenge.role')='agent'
 THEN recipient_id ELSE '' END`

const upgradeIndexesSchema = `
CREATE INDEX active_founders ON agents(id)
 WHERE active=1 AND json_extract(data,'$.founder')=1 AND COALESCE(json_extract(data,'$.banned'),0)=0;
CREATE INDEX upgrade_unleased_hash ON settings(value) WHERE ` + unleasedScope + `;
CREATE INDEX upgrade_maintenance_scope ON settings(` + maintenanceScope + `)
 WHERE key GLOB 'upgrade-maintenance:*' AND json_extract(value,'$.state')='paused';
CREATE INDEX upgrade_permit_scope ON settings(` + permitScope + `) WHERE key GLOB 'upgrade-permit:*';
CREATE INDEX upgrade_executing_scope ON messages(` + executingScope + `)
 WHERE json_extract(data,'$.request.state')='executing' AND json_extract(data,'$.request.action.kind')='upgrade';
CREATE INDEX upgrade_queued_target ON settings(json_extract(value,'$.request.target_id'),json_extract(value,'$.request.role'),key)
 WHERE key GLOB 'upgrade-preflight:*' AND json_extract(value,'$.state')='queued';
`
