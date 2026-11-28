package com.mediator.backup;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;

import java.util.concurrent.atomic.AtomicBoolean;

/**
 * "Back up now": runs for as long as it takes, with a notification, so the
 * first large backup can finish with the screen off.
 */
public final class BackupService extends Service {
    static final AtomicBoolean stop = new AtomicBoolean();
    static volatile boolean active;
    private static final String CHANNEL = "backup";
    private final Handler handler = new Handler(Looper.getMainLooper());

    private Notification notification(String text) {
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE);
        return new Notification.Builder(this, CHANNEL)
                .setSmallIcon(R.drawable.icon)
                .setContentTitle("Backing up to MEDIA-TOR")
                .setContentText(text.replace('\n', ' '))
                .setContentIntent(open)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .build();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        NotificationManager manager = getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "Backup", NotificationManager.IMPORTANCE_LOW));
        startForeground(1, notification("Starting…"));
        if (active) return START_NOT_STICKY;
        active = true;
        stop.set(false);
        // Keeps the processor awake while sending; released when done.
        PowerManager.WakeLock awake = getSystemService(PowerManager.class)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "mediator:backup");
        awake.acquire(6 * 60 * 60 * 1000L);
        Runnable update = new Runnable() {
            @Override
            public void run() {
                if (!active) return;
                manager.notify(1, notification(Backup.status));
                handler.postDelayed(this, 1000);
            }
        };
        handler.post(update);
        new Thread(() -> {
            // An automatic pass may be running: wait for it, then continue.
            while (Backup.running && !stop.get()) {
                try {
                    Thread.sleep(500);
                } catch (InterruptedException e) {
                    break;
                }
            }
            Backup.run(getApplicationContext(), stop::get);
            handler.post(() -> {
                active = false;
                if (awake.isHeld()) awake.release();
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
            });
        }, "backup-now").start();
        return START_NOT_STICKY;
    }

    @Override
    public void onDestroy() {
        stop.set(true);
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
