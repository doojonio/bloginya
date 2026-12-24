import { HttpErrorResponse } from '@angular/common/http';
import { Component, DestroyRef, inject, OnInit, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router } from '@angular/router';
import { finalize, timer } from 'rxjs';
import { BackupService, BackupStatus } from '../../services/backup.service';

const CONNECT_MESSAGES: Record<string, string> = {
  ok: 'Google Drive connected.',
  denied: 'Google Drive access was not granted. Try again and keep the Drive permission ticked.',
  failed: 'Could not connect Google Drive. See the backups service logs.',
};

@Component({
  selector: 'app-backup',
  standalone: false,
  template: `
    <h1>Backups</h1>

    @if (message()) {
      <p class="message">{{ message() }}</p>
    }

    @if (status(); as s) {
      @if (s.connected) {
        <p>Google Drive: connected{{ s.accountEmail ? ' as ' + s.accountEmail : '' }}</p>
      } @else if (s.reconnectNeeded) {
        <p class="error">
          Google access expired or was revoked. Reconnect Google Drive to continue backing up.
        </p>
      } @else {
        <p>Google Drive is not connected. Backups cannot be saved until you connect it.</p>
      }

      @if (s.lastRun; as run) {
        <p>
          Last backup ({{ run.trigger }}): {{ run.at | date: 'medium' }} —
          @if (run.ok) {
            ok, {{ run.sizeBytes | filesize }}
            @if (run.driveUrl) {
              (<a [href]="run.driveUrl" target="_blank" rel="noopener">open in Drive</a>)
            }
          } @else {
            <span class="error">failed: {{ run.error }}</span>
          }
        </p>
        @if (run.warning) {
          <p class="error">{{ run.warning }}</p>
        }
      } @else {
        <p>No backups yet.</p>
      }

      <p>Next scheduled backup: {{ s.nextRun | date: 'medium' }}</p>

      @if (s.running) {
        <mat-progress-bar mode="indeterminate" class="progress-bar"></mat-progress-bar>
        <p>Backup in progress...</p>
      }

      <div class="actions">
        @if (s.connected) {
          <button matButton="filled" [disabled]="s.running || busy()" (click)="run()">
            Back up now
          </button>
          <button matButton="outlined" [disabled]="s.running || busy()" (click)="disconnect()">
            Disconnect
          </button>
        } @else {
          <a matButton="filled" href="/api/backups/google/connect">
            {{ s.reconnectNeeded ? 'Reconnect' : 'Connect' }} Google Drive
          </a>
        }
      </div>
    } @else if (loadFailed()) {
      <p class="error">Could not load backup status.</p>
    }
  `,
  styles: `
    :host {
      display: block;
    }

    p {
      margin: 0;
    }

    .progress-bar {
      margin: 1rem 0;
    }

    .actions {
      display: flex;
      gap: 0.5rem;
      margin-top: 1rem;
    }

    .error {
      color: var(--mat-sys-error);
    }

    a {
      color: var(--mat-sys-secondary);
    }

    a[matButton] {
      color: var(--mat-sys-on-primary);
    }
  `,
})
export class BackupComponent implements OnInit {
  private readonly backupS = inject(BackupService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly destroyRef = inject(DestroyRef);

  status = signal<BackupStatus | null>(null);
  loadFailed = signal(false);
  busy = signal(false);
  message = signal<string | null>(null);

  ngOnInit() {
    const result = this.route.snapshot.queryParamMap.get('backup_connect');
    if (result) {
      this.message.set(CONNECT_MESSAGES[result] ?? null);
      this.router.navigate([], {
        queryParams: { backup_connect: null },
        queryParamsHandling: 'merge',
        replaceUrl: true,
      });
    }

    this.refresh();
  }

  run() {
    this.busy.set(true);
    this.message.set(null);
    this.backupS
      .run()
      .pipe(finalize(() => this.busy.set(false)))
      .subscribe({
        next: () => this.refresh(),
        error: (e: HttpErrorResponse) => {
          this.message.set(e.error?.error ?? 'Could not start the backup.');
          this.refresh();
        },
      });
  }

  disconnect() {
    if (!confirm('Disconnect Google Drive? Scheduled backups will fail until you connect it again.')) {
      return;
    }

    this.busy.set(true);
    this.message.set(null);
    this.backupS
      .disconnect()
      .pipe(finalize(() => this.busy.set(false)))
      .subscribe({
        next: () => this.refresh(),
        error: (e: HttpErrorResponse) => {
          this.message.set(e.error?.error ?? 'Could not disconnect.');
        },
      });
  }

  private refresh() {
    this.backupS.status().subscribe({
      next: (s) => {
        this.loadFailed.set(false);
        this.status.set(s);

        // poll while a backup is in progress
        if (s.running) {
          timer(3000)
            .pipe(takeUntilDestroyed(this.destroyRef))
            .subscribe(() => this.refresh());
        }
      },
      error: () => this.loadFailed.set(true),
    });
  }
}
