package com.mediator.backup;

import android.app.DownloadManager;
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

import com.mediator.backup.core.Server;

import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * Downloads what was chosen, with a notification, so that it finishes with the
 * screen off.
 */
public final class DownloadService extends Service {
    static final AtomicBoolean stop = new AtomicBoolean();
    static volatile boolean active;
    /** What the screen shows: progress while running, then how it ended. */
    static volatile String status = "";
    private static List<Server.Entry> chosen;

    private static final String CHANNEL = "downloads";
    /** After this many failures in a row, something larger is wrong. */
    private static final int GIVE_UP = 3;
    private final Handler handler = new Handler(Looper.getMainLooper());

    /** Remembers what to fetch; false if a download is already running. */
    static synchronized boolean choose(List<Server.Entry> entries) {
        if (active) return false;
        chosen = new ArrayList<>(entries);
        return true;
    }

    private static synchronized List<Server.Entry> take() {
        List<Server.Entry> out = chosen;
        chosen = null;
        return out;
    }

    private Notification notification(String title, String text, boolean ongoing) {
        Intent screen = ongoing ? new Intent(this, FilesActivity.class) : new Intent(DownloadManager.ACTION_VIEW_DOWNLOADS);
        PendingIntent open = PendingIntent.getActivity(this, 1, screen, PendingIntent.FLAG_IMMUTABLE);
        return new Notification.Builder(this, CHANNEL)
                .setSmallIcon(R.drawable.icon)
                .setContentTitle(title)
                .setContentText(text.replace('\n', ' '))
                .setContentIntent(open)
                .setOngoing(ongoing)
                .setOnlyAlertOnce(true)
                .setAutoCancel(!ongoing)
                .build();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        NotificationManager manager = getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "Downloads", NotificationManager.IMPORTANCE_LOW));
        startForeground(2, notification("Downloading from MEDIA-TOR", "Starting…", true));
        List<Server.Entry> entries = take();
        if (active || entries == null) {
            if (!active) stopSelf();
            return START_NOT_STICKY;
        }
        active = true;
        stop.set(false);
        status = "Preparing…";
        PowerManager.WakeLock awake = getSystemService(PowerManager.class)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "mediator:download");
        awake.acquire(6 * 60 * 60 * 1000L);
        Runnable update = new Runnable() {
            @Override
            public void run() {
                if (!active) return;
                manager.notify(2, notification("Downloading from MEDIA-TOR", status, true));
                handler.postDelayed(this, 1000);
            }
        };
        handler.post(update);
        new Thread(() -> {
            String result = fetch(entries);
            handler.post(() -> {
                status = result;
                active = false;
                if (awake.isHeld()) awake.release();
                stopForeground(STOP_FOREGROUND_REMOVE);
                manager.notify(3, notification("Download finished", result, false));
                stopSelf();
            });
        }, "download").start();
        return START_NOT_STICKY;
    }

    private static final class Wanted {
        final Server.Entry file;
        final String to;

        Wanted(Server.Entry file, String to) {
            this.file = file;
            this.to = to;
        }
    }

    private String fetch(List<Server.Entry> entries) {
        int saved = 0, already = 0, failed = 0, inARow = 0;
        String problem = "";
        try {
            Server server = Store.server(getApplicationContext());
            List<Wanted> wanted = new ArrayList<>();
            for (Server.Entry e : entries) {
                if (!e.dir) {
                    wanted.add(new Wanted(e, e.name));
                    continue;
                }
                Server.Listing below = server.files(e.path);
                if (below.truncated) problem = "\nThere were too many files: choose smaller folders for the rest.";
                // The top of the server is saved under a name too.
                String top = !e.path.isEmpty() ? e.name : below.all ? "My Drive" : below.name;
                for (Server.Entry f : below.entries) {
                    String rest = e.path.isEmpty() ? f.path : f.path.substring(e.path.length() + 1);
                    wanted.add(new Wanted(f, top + "/" + rest));
                }
            }
            if (wanted.isEmpty()) return "There were no files to download.";
            int number = 0;
            for (Wanted w : wanted) {
                if (stop.get()) return "Stopped. " + saved + " downloaded.";
                String label = "Downloading " + (++number) + " of " + wanted.size() + "\n" + w.to;
                status = label;
                try {
                    boolean fresh = Downloads.save(getApplicationContext(), server, w.file, w.to, new Server.Progress() {
                        @Override
                        public void sent(long bytes, long all) {
                            status = label + "\n" + (all > 0 ? bytes * 100 / all : 100) + "%";
                        }

                        @Override
                        public boolean cancelled() {
                            return stop.get();
                        }
                    });
                    if (fresh) saved++;
                    else already++;
                    inARow = 0;
                } catch (Server.Cancelled e) {
                    return "Stopped. " + saved + " downloaded.";
                } catch (Server.Local e) {
                    return saved + " downloaded, then stopped: " + e.getMessage();
                } catch (Server.Refused e) {
                    if (e.status == 401) throw e;
                    failed++;
                    problem = "\n" + w.to + ": " + e.getMessage();
                    inARow++;
                } catch (IOException | SecurityException e) {
                    failed++;
                    problem = "\n" + w.to + ": " + e.getMessage();
                    inARow++;
                }
                if (inARow >= GIVE_UP) return saved + " downloaded, then stopped after several failures." + problem;
            }
        } catch (IOException e) {
            return "Could not download: " + e.getMessage();
        } catch (RuntimeException e) {
            return "Download stopped: " + e.getMessage();
        }
        return saved + (saved == 1 ? " file" : " files") + " downloaded" + (already > 0 ? ", " + already + " already here" : "")
                + (failed > 0 ? ", " + failed + " failed" : "") + ". In Downloads, under MEDIA-TOR." + problem;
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
