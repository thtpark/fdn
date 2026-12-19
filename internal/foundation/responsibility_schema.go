package foundation

// SQL16. Task activity advances only the next wake-up, coalescing a burst
// into one check. Project epoch changes invalidate outstanding observations.
// Archiving pauses assignments until the Founder explicitly resumes them.
var responsibilitySchema = `
CREATE TABLE responsibilities (
 id TEXT PRIMARY KEY,
 project_id TEXT NOT NULL REFERENCES projects(id),
 owner_id TEXT NOT NULL REFERENCES agents(id),
 data BLOB NOT NULL
);
CREATE INDEX responsibilities_project ON responsibilities(project_id, id);
CREATE INDEX responsibilities_owner ON responsibilities(owner_id, id);
CREATE TABLE responsibility_followups (
 responsibility_id TEXT NOT NULL REFERENCES responsibilities(id),
 fingerprint TEXT NOT NULL,
 task_id TEXT NOT NULL REFERENCES tasks(id),
 PRIMARY KEY(responsibility_id, fingerprint)
);
CREATE TRIGGER responsibilities_activity AFTER INSERT ON events WHEN NEW.topic='task' BEGIN
 UPDATE responsibilities SET data=json_set(data,'$.next_check_at', NEW.created_at+60)
 WHERE project_id=NEW.project_id AND json_extract(data,'$.trigger')='project'
 AND json_extract(data,'$.next_check_at')>NEW.created_at+60;
END;
CREATE TRIGGER responsibilities_project_epoch AFTER UPDATE OF data ON projects
WHEN json_extract(OLD.data,'$.epoch') IS NOT json_extract(NEW.data,'$.epoch') BEGIN
 UPDATE responsibilities SET data=json_set(data,
  '$.revision',json_extract(data,'$.revision')+1,
  '$.paused',json(CASE WHEN json_extract(NEW.data,'$.archived') OR json_extract(data,'$.paused') THEN 'true' ELSE 'false' END),
  '$.next_check_at',CASE WHEN json_extract(NEW.data,'$.archived') THEN 0 ELSE json_extract(data,'$.next_check_at') END,
  '$.fingerprint','')
 WHERE project_id=NEW.id;
END;
CREATE TRIGGER responsibilities_owner_mode AFTER UPDATE OF data ON agents
WHEN json_extract(OLD.data,'$.mode') IS NOT json_extract(NEW.data,'$.mode') BEGIN
 UPDATE responsibilities SET data=json_set(data,'$.revision',json_extract(data,'$.revision')+1)
 WHERE owner_id=NEW.id;
END;
` + dataUpdateTriggers("responsibilities", "OLD.data IS NOT NEW.data")
