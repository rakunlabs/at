import axios from 'axios';

const api = axios.create({ baseURL: 'api/v1' });

export interface MailSettings {
  version: number;
  enabled: boolean;
  provider: 'smtp' | 'nightmail';
  from: string;
  from_name: string;
  smtp: { host: string; port: number; security: 'tls' | 'starttls' | 'none'; username: string; password: string };
  nightmail: { base_url: string; api_key: string };
}

export async function getMailSettings(): Promise<MailSettings> {
  return (await api.get<MailSettings>('settings/mail')).data;
}

export async function saveMailSettings(settings: MailSettings): Promise<MailSettings> {
  return (await api.put<MailSettings>('settings/mail', settings)).data;
}

export async function testMailSettings(settings: MailSettings, to: string): Promise<{ ok: boolean; message: string }> {
  return (await api.post('settings/mail/test', { ...settings, to }, { timeout: 40000 })).data;
}
