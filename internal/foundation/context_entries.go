package foundation

// Compare neighbors in history order, since comment IDs are random and
// timestamps can tie. Page only after grouping, so page boundaries cannot
// split a run of equivalent updates. Keep parents of replies even when a
// newer update supersedes them. A missing provenance record breaks a group.
//
// Older workers did not tag status updates. For these, require a current
// assignee deferral AND the author's exact readiness operation receipt. Read
// only the invocation key ranges of authors who have candidate deferrals.
// A read never creates a disposition or changes the source discussion.
const contextEntriesQuery = `WITH discussion AS MATERIALIZED (
 SELECT e.id, e.author_id, h.sequence, h.action, h.reason, a.state, json_extract(e.data,'$.parent_id') AS parent,
   CASE WHEN a.state='deferred' AND e.kind='comment' AND h.action='create'
     AND json_extract(e.data,'$.generation')=1 AND json_extract(e.data,'$.revision')=1
     AND json_extract(e.data,'$.review') IS NULL AND json_extract(e.data,'$.parent_id') IS NULL
     AND coalesce(json_array_length(e.data,'$.mentions'),0)=0
     AND coalesce(json_array_length(e.data,'$.attachments'),0)=0
     AND instr(json_extract(e.data,'$.body'),'@{')=0
     AND json_extract(e.data,'$.body') NOT GLOB '*[?？؟]*'
     AND json_extract(author.data,'$.founder')=0 THEN 1 END AS legacy
 FROM entries e JOIN tasks t ON t.id=e.task_id JOIN agents author ON author.id=e.author_id
 LEFT JOIN histories h ON h.sequence=(SELECT sequence FROM histories WHERE source_id=e.id ORDER BY sequence DESC LIMIT 1)
 LEFT JOIN attention a ON a.agent_id=t.assignee_id AND a.entry_id=e.id AND a.generation=1
 WHERE e.task_id=?
), receipts AS MATERIALIZED (
 SELECT actor_id, json_extract(result,'$.id') AS entry_id
 FROM operations WHERE actor_id IN (SELECT author_id FROM discussion WHERE legacy=1)
 AND operation_id GLOB 'invocation_????????????????????????????????.readiness-feedback'
 AND substr(operation_id,12,32) NOT GLOB '*[^0-9a-f]*'
 AND json_extract(result,'$.kind')='entries'
), keyed AS (
 SELECT d.id,d.sequence,
   CASE WHEN d.action='` + readinessUpdate + `' AND d.state='deferred' THEN d.author_id || ':' || d.reason
        WHEN d.legacy=1 AND (d.author_id,d.id) IN (SELECT actor_id,entry_id FROM receipts)
        THEN d.author_id || ':legacy' END AS context
 FROM discussion d
), ordered AS (
 SELECT id, context, lead(context) OVER (ORDER BY sequence) AS next_context FROM keyed
)
SELECT e.data FROM ordered o JOIN entries e ON e.id=o.id
WHERE o.id>? AND (o.context IS NULL OR o.context IS NOT o.next_context OR o.id IN (SELECT parent FROM discussion WHERE parent IS NOT NULL))
ORDER BY o.id LIMIT ?`
