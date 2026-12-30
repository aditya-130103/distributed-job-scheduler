package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

func validDeliveryUUID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	raw := strings.ReplaceAll(id, "-", "")
	if len(raw) != 32 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

// Length-prefixed, sorted fields match Redis Lua without storing their contents.
// SHA-1 is an equality guard here, never a credential or signature.
func deliveryFingerprint(values map[string]interface{}) (string, error) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	h := sha1.New()
	for _, key := range keys {
		value, ok := values[key].(string)
		if !ok {
			return "", fmt.Errorf("non-string stream field")
		}
		fmt.Fprintf(h, "%d:%s%d:%s", len(key), key, len(value), value)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

const streamGuardLua = `
local function atOrBefore(a,b)
  local am,as = string.match(a,'^(%d+)%-(%d+)$')
  local bm,bs = string.match(b,'^(%d+)%-(%d+)$')
  if not am or not bm then return false end
  if #am ~= #bm then return #am < #bm end
  if am ~= bm then return am < bm end
  if #as ~= #bs then return #as < #bs end
  return as <= bs
end
local function fingerprint(fields)
  local names,values = {},{}
  for i=1,#fields,2 do
    if values[fields[i]] ~= nil then return '' end
    table.insert(names,fields[i]); values[fields[i]]=fields[i+1]
  end
  table.sort(names)
  local chunks={}
  for _,name in ipairs(names) do
    local value=values[name]
    table.insert(chunks,string.len(name)..':'..name..string.len(value)..':'..value)
  end
  return redis.sha1hex(table.concat(chunks))
end
`

// No removal unless the snapshot still exists and all groups have read it.
// Only our workers group's stale PEL tracking may be cleared by this service.
var releaseStreamEntry = redis.NewScript(streamGuardLua + `
local entry=redis.call('XRANGE',KEYS[1],ARGV[1],ARGV[1],'COUNT',1)
if #entry == 0 or fingerprint(entry[1][2]) ~= ARGV[2] then return 0 end
local groups=redis.call('XINFO','GROUPS',KEYS[1])
if #groups > 16 then return 0 end
local own=false
local removing=ARGV[3]=='delete'
if removing then
  local now=redis.call('TIME')
  local cutoff=tonumber(now[1])*1000+math.floor(tonumber(now[2])/1000)-tonumber(ARGV[4])
  local ms=tonumber(string.match(ARGV[1],'^(%d+)%-'))
  if not ms or ms > cutoff then return 0 end
end
for _,g in ipairs(groups) do
  local info={}
  for i=1,#g,2 do info[g[i]]=g[i+1] end
  local ours=KEYS[1]=='jobs' and info['name']=='workers'
  if removing or ours then
    if not atOrBefore(ARGV[1],info['last-delivered-id']) then return 0 end
    local pending=redis.call('XPENDING',KEYS[1],info['name'],ARGV[1],ARGV[1],1)
    if ours then
      own=true
      if #pending>0 and pending[1][3]<tonumber(ARGV[5]) then return 0 end
    elseif #pending>0 then return 0 end
  end
end
if KEYS[1]=='jobs' and not own then return 0 end
local ack=0
if own then ack=redis.call('XACK',KEYS[1],'workers',ARGV[1]) end
if removing then
  local deleted=redis.call('XDEL',KEYS[1],ARGV[1])
  if deleted>0 then return 2 end
end
return ack
`)

var acknowledgeTombstone = redis.NewScript(`
if #redis.call('XRANGE',KEYS[1],ARGV[1],ARGV[1],'COUNT',1)>0 then return 0 end
local pending=redis.pcall('XPENDING',KEYS[1],'workers',ARGV[1],ARGV[1],1)
if pending.err or #pending==0 or pending[1][3]<tonumber(ARGV[2]) then return 0 end
return redis.call('XACK',KEYS[1],'workers',ARGV[1])
`)

func quarantineDelivery(ctx context.Context, pool *pgxpool.Pool, client *redis.Client, stream string, message redis.XMessage, reason string, grace time.Duration) error {
	fingerprint, err := deliveryFingerprint(message.Values)
	if err != nil {
		return err
	}
	var jobID, eventID *string
	if id := getString(message.Values, "id"); validDeliveryUUID(id) {
		jobID = &id
	}
	if id := getString(message.Values, "event_id"); validDeliveryUUID(id) {
		eventID = &id
	}
	var attempt *int64
	text := getString(message.Values, "attempt")
	if text == "" {
		text = getString(message.Values, "retry_count")
	}
	if n, err := strconv.ParseInt(text, 10, 32); err == nil && n >= 0 {
		attempt = &n
	}
	tag, err := pool.Exec(ctx, `INSERT INTO stream_quarantine(stream,message_id,fingerprint,reason,job_id,event_id,attempt,field_count)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, stream, message.ID, fingerprint, reason, jobID, eventID, attempt, len(message.Values))
	if err != nil {
		return err
	} // No acknowledgement of uncommitted evidence.
	if tag.RowsAffected() == 1 {
		streamMaintenanceEvents.WithLabelValues(stream, "quarantined").Inc()
	}
	var acked int
	if reason == "missing_stream_entry" {
		acked, err = acknowledgeTombstone.Run(ctx, client, []string{stream}, message.ID, grace.Milliseconds()).Int()
	} else if stream == "jobs" {
		acked, err = releaseStreamEntry.Run(ctx, client, []string{stream}, message.ID, fingerprint, "ack", 0, grace.Milliseconds()).Int()
	}
	if err != nil {
		return err
	}
	if acked > 0 {
		streamMaintenanceEvents.WithLabelValues(stream, "quarantine_acknowledged").Inc()
	}
	level := slog.LevelDebug
	if tag.RowsAffected() == 1 || acked > 0 {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "delivery.quarantined", "stream", stream, "message_id", message.ID, "reason", reason, "record_created", tag.RowsAffected() == 1, "acknowledged", acked > 0)
	return nil
}
