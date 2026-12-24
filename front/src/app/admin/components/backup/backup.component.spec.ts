import { DatePipe } from '@angular/common';
import { provideHttpClient } from '@angular/common/http';
import {
  HttpTestingController,
  provideHttpClientTesting,
} from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatButtonModule } from '@angular/material/button';
import { MatProgressBar } from '@angular/material/progress-bar';
import { provideRouter } from '@angular/router';
import { NgxFilesizeModule } from 'ngx-filesize';
import { BackupService, BackupStatus } from '../../services/backup.service';
import { BackupComponent } from './backup.component';

const status = (patch: Partial<BackupStatus> = {}): BackupStatus => ({
  connected: false,
  reconnectNeeded: false,
  accountEmail: '',
  running: false,
  lastRun: null,
  nextRun: '2026-12-27T03:00:00Z',
  ...patch,
});

describe('BackupComponent', () => {
  let fixture: ComponentFixture<BackupComponent>;
  let http: HttpTestingController;

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      declarations: [BackupComponent],
      imports: [MatButtonModule, MatProgressBar, DatePipe, NgxFilesizeModule],
      providers: [
        BackupService,
        provideRouter([]),
        provideHttpClient(),
        provideHttpClientTesting(),
      ],
    }).compileComponents();

    http = TestBed.inject(HttpTestingController);
    fixture = TestBed.createComponent(BackupComponent);
    fixture.detectChanges();
  });

  afterEach(() => http.verify());

  it('offers to connect Google Drive when not connected', () => {
    http.expectOne('/api/backups/status').flush(status());
    fixture.detectChanges();

    const text = fixture.nativeElement.textContent;
    expect(text).toContain('not connected');
    expect(fixture.nativeElement.querySelector('a[href="/api/backups/google/connect"]')).toBeTruthy();
    expect(fixture.nativeElement.textContent).not.toContain('Back up now');
  });

  it('starts a backup with the button', () => {
    http
      .expectOne('/api/backups/status')
      .flush(status({ connected: true, accountEmail: 'owner@example.com' }));
    fixture.detectChanges();

    const button: HTMLButtonElement = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button')
    ).find((b) => b.textContent?.includes('Back up now'))!;
    button.click();

    http.expectOne({ method: 'POST', url: '/api/backups/run' }).flush(null, {
      status: 202,
      statusText: 'Accepted',
    });
    http
      .expectOne('/api/backups/status')
      .flush(status({ connected: true, running: true }));
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Backup in progress');
  });
});
