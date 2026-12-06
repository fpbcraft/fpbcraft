'use client';

import {useEffect, useState} from 'react';
import Link from 'next/link';
import {api} from '@/lib/api';

type Settings = {
  enabled: boolean;
  gate_url: string;
  backend: string;
  route_host: string;
  mode: 'auto' | 'maintenance' | 'custom';
  reason: string;
  eta: string;
};
type Status = {
  settings: Settings;
  state: string;
  crafty_state: string;
  backend_ready: boolean;
  gate_connected: boolean;
  fallback_title: string;
  fallback_message: string;
  checked_at: string;
  error?: string;
};

function useStatus() {
  const [status, setStatus] = useState<Status | null>(null);
  const [error, setError] = useState('');
  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const next = await api<Status>('/api/server/status');
        if (active) {setStatus(next); setError('');}
      } catch (err) {
        if (active) setError(String(err));
      } finally {
        if (active) timer = setTimeout(refresh, 5000);
      }
    }
    void refresh();
    return () => {active = false; clearTimeout(timer);};
  }, []);
  return {status, setStatus, error};
}

export function ServerStatusIndicator() {
  const {status, error} = useStatus();
  if (!status?.settings.enabled) return null;
  return <Link href="/#server-status" className="mb-3 flex items-center gap-2 text-xs">
    <span className={'badge badge-sm ' + (error || status.error ? 'badge-warning' : status.state === 'online' ? 'badge-success' : 'badge-ghost')}>
      {error ? 'Status unavailable' : status.state}
    </span>
    {status.gate_connected && !error ? 'Gate connected' : 'Gate not synchronized'}
  </Link>;
}

export function ServerStatusPanel() {
  const {status, setStatus, error} = useStatus();
  const [draft, setDraft] = useState<Settings | null>(null);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const [minutes, setMinutes] = useState('');
  const form = draft ?? status?.settings;
  function edit<K extends keyof Settings>(key: K, value: Settings[K]) {
    if (form) setDraft({...form, [key]:value});
  }
  async function save() {
    if (!form) return;
    setBusy(true); setMessage('');
    try {
      const next = {...form, eta: form.mode === 'auto' ? '' : minutes ? new Date(Date.now()+Number(minutes)*60000).toISOString() : form.eta};
      const saved = await api<Status>('/api/server/status', {method:'PUT',body:JSON.stringify(next)});
      setStatus(saved); setDraft(null); setMinutes('');
      setMessage('Saved. Gate synchronizes on the next status check.');
    } catch (err) {setMessage(String(err));}
    finally {setBusy(false);}
  }
  async function control(action: 'start'|'stop'|'restart') {
    if (!window.confirm(action + ' Minecraft through Crafty?')) return;
    setBusy(true);setMessage('');
    try {
      await api('/api/server/'+action,{method:'POST'});
      setStatus(await api<Status>('/api/server/status'));
      setDraft(null);
      setMessage('Crafty accepted the action. Readiness is checked separately.');
    } catch(err) {setMessage(String(err));}
    finally {setBusy(false);}
  }
  if (!form) return <section id="server-status" className="panel mb-4 p-4 text-sm">{error || 'Loading server status…'}</section>;
  return <section id="server-status" className="panel mb-4">
    <div className="panel-header">
      <div><div className="section-label">Gate Lite</div><h2 className="text-sm font-semibold">Server status</h2></div>
      <span className="badge badge-ghost">{!status?.settings.enabled ? 'Disabled' : status.state}</span>
    </div>
    <div className="grid gap-4 p-4 md:grid-cols-2">
      <div className="space-y-3">
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" className="checkbox checkbox-sm" checked={form.enabled} onChange={e=>edit('enabled',e.target.checked)}/> Manage Gate fallback status</label>
        {form.enabled && <>
          <div className="grid gap-2 sm:grid-cols-2">
            <label className="text-xs">Gate API URL<input className="input input-bordered input-sm mt-1 w-full" value={form.gate_url} onChange={e=>edit('gate_url',e.target.value)}/></label>
            <label className="text-xs">Backend address<input className="input input-bordered input-sm mt-1 w-full" value={form.backend} onChange={e=>edit('backend',e.target.value)}/></label>
          </div>
          <label className="block text-xs">Gate route host<input className="input input-bordered input-sm mt-1 w-full" value={form.route_host} onChange={e=>edit('route_host',e.target.value)}/></label>
          <label className="block text-xs">Status mode<select className="select select-bordered select-sm mt-1 w-full" value={form.mode} onChange={e=>edit('mode',e.target.value as Settings['mode'])}>
            <option value="auto">Automatic</option><option value="maintenance">Maintenance</option><option value="custom">Custom message</option>
          </select></label>
          {form.mode !== 'auto' && <>
            <label className="block text-xs">Reason / message<input maxLength={100} className="input input-bordered input-sm mt-1 w-full" value={form.reason} onChange={e=>edit('reason',e.target.value)}/></label>
            <label className="block text-xs">ETA (minutes from save, optional)<input type="number" min={1} max={1440} className="input input-bordered input-sm mt-1 w-full" value={minutes} onChange={e=>setMinutes(e.target.value)}/></label>
            {form.eta && <div className="flex items-center gap-2 text-xs">Current ETA: {new Date(form.eta).toLocaleString()} <button className="btn btn-ghost btn-xs" onClick={()=>edit('eta','')}>Clear</button></div>}
          </>}
        </>}
        <button className="btn btn-primary btn-sm" disabled={busy} onClick={()=>void save()}>Save status settings</button>
      </div>
      <div className="space-y-3">
        <div className="text-xs text-base-content/60">Crafty: {status?.crafty_state || 'unknown'} · Backend: {status?.backend_ready ? 'ready' : 'not ready'} · Gate: {status?.gate_connected ? 'connected' : 'not synchronized'}</div>
        <div className="rounded-md border border-base-300 bg-base-200 p-3">
          <div className="section-label mb-2">Last reconciled fallback</div>
          <div className="font-semibold text-warning">FPBCraft — {status?.fallback_title || 'Unknown'}</div>
          <div className="text-sm">{status?.fallback_message || 'Enable status management first.'}</div>
        </div>
        <p className="text-xs text-base-content/60">Fallback applies only when the backend does not respond. It does not block logins to a running server. Start or Restart clears the override. Disabling management leaves Gate's last runtime fallback in place until Gate reloads or restarts.</p>
        <div className="flex flex-wrap gap-2">
          {(['start','stop','restart'] as const).map(action=><button key={action} disabled={busy} className="btn btn-outline btn-sm capitalize" onClick={()=>void control(action)}>{action}</button>)}
        </div>
      </div>
      {(message || error || status?.error) && <div role="status" className="text-xs break-words md:col-span-2">{[message,error,status?.error].filter(Boolean).join(' · ')}</div>}
    </div>
  </section>;
}
