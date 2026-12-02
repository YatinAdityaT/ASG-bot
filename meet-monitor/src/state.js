(function (root, factory) {
  const api = factory();
  root.MMParticipantTracker = api.ParticipantTracker;
  root.MMLeftParticipantName = api.leftParticipantName;
  if (typeof module === 'object' && module.exports) module.exports = api;
})(typeof globalThis === 'object' ? globalThis : this, () => {
  class ParticipantTracker {
    constructor(stabilityMs = 2000) {
      this.stabilityMs = stabilityMs;
      this.roster = new Map();
      this.departed = new Set();
      this.candidates = new Map();
    }

    update(now, observedAt = Date.now(), suppressNew = false) {
      const changes = [];
      for (const id of this.departed) {
        if (!now.has(id)) this.departed.delete(id);
      }
      for (const key of this.candidates.keys()) {
        const separator = key.lastIndexOf(':');
        if (!now.has(key.slice(0, separator))) this.candidates.delete(key);
      }
      for (const [id, cur] of now) {
        if (this.departed.has(id)) continue;
        const prev = this.roster.get(id);
        if (!prev) {
          const name = String(cur.name || '').trim();
          if (!name) continue;
          for (const [staleId, stale] of this.roster) {
            if (now.has(staleId) || stale.name !== name) continue;
            this.roster.delete(staleId);
            this.candidates.delete(`${staleId}:name`);
            this.candidates.delete(`${staleId}:cam`);
            this.candidates.delete(`${staleId}:mic`);
          }
          const confirmed = { ...cur, name };
          this.roster.set(id, confirmed);
          if (!suppressNew) changes.push({ type: 'join', id, cur: confirmed });
          continue;
        }

        const observed = {
          ...cur,
          name: String(cur.name || '').trim() || prev.name
        };
        this.roster.set(id, {
          ...observed,
          name: prev.name,
          cam: prev.cam,
          mic: prev.mic
        });

        for (const field of ['name', 'cam', 'mic']) {
          const key = `${id}:${field}`;
          if (observed[field] === prev[field]) {
            this.candidates.delete(key);
            continue;
          }

          const candidate = this.candidates.get(key);
          if (!candidate || candidate.value !== observed[field]) {
            this.candidates.set(key, {
              value: observed[field],
              since: observedAt
            });
            continue;
          }
          if (observedAt - candidate.since < this.stabilityMs) continue;

          const confirmed = { ...this.roster.get(id), [field]: candidate.value };
          this.roster.set(id, confirmed);
          this.candidates.delete(key);
          if (field === 'name') continue;
          const type = field === 'cam'
            ? (candidate.value ? 'cam_on' : 'cam_off')
            : (candidate.value === 'muted' ? 'mic_muted' : 'mic_unmuted');
          changes.push({ type, id, cur: confirmed });
        }
      }
      return changes;
    }

    nextDeadline() {
      let deadline = null;
      for (const candidate of this.candidates.values()) {
        const candidateDeadline = candidate.since + this.stabilityMs;
        if (deadline === null || candidateDeadline < deadline) deadline = candidateDeadline;
      }
      return deadline;
    }

    leave(id) {
      const cur = this.roster.get(id);
      if (!cur) return null;
      this.roster.delete(id);
      this.departed.add(id);
      this.candidates.delete(`${id}:name`);
      this.candidates.delete(`${id}:cam`);
      this.candidates.delete(`${id}:mic`);
      return { type: 'leave', id, cur };
    }
  }

  const leftParticipantName = text => {
    const match = String(text || '').trim()
      .match(/^(.+?) (?:has left|left) the (?:call|meeting)$/i);
    return match?.[1]?.trim() || null;
  };

  return { ParticipantTracker, leftParticipantName };
});
