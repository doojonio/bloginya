import { HttpClient } from '@angular/common/http';
import { inject, Injectable } from '@angular/core';

export interface BackupRun {
  at: string;
  trigger: 'manual' | 'scheduled';
  ok: boolean;
  error?: string;
  warning?: string;
  sizeBytes: number;
  durationSec: number;
  driveUrl?: string;
}

export interface BackupStatus {
  connected: boolean;
  reconnectNeeded: boolean;
  accountEmail: string;
  running: boolean;
  lastRun: BackupRun | null;
  nextRun: string;
}

@Injectable()
export class BackupService {
  private readonly http = inject(HttpClient);

  status() {
    return this.http.get<BackupStatus>('/api/backups/status');
  }

  run() {
    return this.http.post<void>('/api/backups/run', null);
  }

  disconnect() {
    return this.http.post<void>('/api/backups/google/disconnect', null);
  }
}
