package com.mediator.backup;

import android.Manifest;
import android.content.ContentResolver;
import android.content.ContentUris;
import android.content.Context;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.MediaStore;

import com.mediator.backup.core.Names;
import com.mediator.backup.core.Server;

import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.function.BooleanSupplier;

/** One pass of the backup: find new media and send it. Nothing is ever deleted. */
final class Backup {
    /** What the screen shows. */
    static volatile String status = "";
    static volatile boolean running;

    private static final AtomicBoolean busy = new AtomicBoolean();
    private static final int BATCH = 200;

    private static final class Media {
        String id, path;
        Uri uri;
        long size, modified;
        boolean image;
    }

    private Backup() {
    }

    static String permissionFor(String kind) {
        if (android.os.Build.VERSION.SDK_INT < 33) return Manifest.permission.READ_EXTERNAL_STORAGE;
        switch (kind) {
            case "photos": return Manifest.permission.READ_MEDIA_IMAGES;
            case "videos": return Manifest.permission.READ_MEDIA_VIDEO;
            default: return Manifest.permission.READ_MEDIA_AUDIO;
        }
    }

    static boolean granted(Context context, String permission) {
        return context.checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED;
    }

    private static void find(Context context, String kind, Uri collection, List<Media> out) {
        if (!Store.enabled(context, kind) || !granted(context, permissionFor(kind))) return;
        String[] columns = {
                MediaStore.MediaColumns._ID, MediaStore.MediaColumns.DISPLAY_NAME,
                MediaStore.MediaColumns.RELATIVE_PATH, MediaStore.MediaColumns.SIZE,
                MediaStore.MediaColumns.DATE_MODIFIED,
        };
        // Newest first: what was just taken matters most.
        try (Cursor c = context.getContentResolver().query(collection, columns, null, null,
                MediaStore.MediaColumns.DATE_MODIFIED + " DESC")) {
            while (c != null && c.moveToNext()) {
                Media m = new Media();
                long row = c.getLong(0);
                m.size = c.getLong(3);
                m.modified = c.getLong(4) * 1000;
                if (m.size <= 0) continue;
                // What came from the server is not sent back to it.
                String where = c.getString(2);
                if (where != null && where.startsWith(Downloads.FOLDER)) continue;
                m.id = kind + ":" + row + ":" + m.size + ":" + m.modified;
                if (Store.files(context).isDone(m.id)) continue;
                m.uri = ContentUris.withAppendedId(collection, row);
                m.path = Names.path(c.getString(2), c.getString(1));
                m.image = kind.equals("photos");
                out.add(m);
            }
        }
    }

    /**
     * Runs a pass unless one is already running. Returns false if it should be
     * tried again later.
     */
    static boolean run(Context context, BooleanSupplier stop) {
        if (!Store.paired(context) || !busy.compareAndSet(false, true)) return true;
        // Ends the pass if the phone is connected anew while it runs.
        String pairing = Store.prefs(context).getString("token", "");
        BooleanSupplier cancelled = () -> stop.getAsBoolean()
                || !pairing.equals(Store.prefs(context).getString("token", ""));
        running = true;
        int sent = 0, failed = 0;
        String problem = null;
        boolean retry = false;
        try {
            status = "Looking for new files…";
            List<Media> found = new ArrayList<>();
            find(context, "photos", MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL), found);
            find(context, "videos", MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL), found);
            find(context, "audio", MediaStore.Audio.Media.getContentUri(MediaStore.VOLUME_EXTERNAL), found);
            Server server = found.isEmpty() ? null : Store.server(context);
            if (found.isEmpty()) checkIn(context, pairing);

            for (int start = 0; start < found.size() && !cancelled.getAsBoolean(); start += BATCH) {
                List<Media> batch = found.subList(start, Math.min(start + BATCH, found.size()));
                List<Server.Item> items = new ArrayList<>();
                for (Media m : batch) items.add(new Server.Item(m.path, m.size, m.modified));
                List<Integer> missing = server.missing(items);
                if (cancelled.getAsBoolean()) break;
                for (int i = 0; i < batch.size(); i++) {
                    if (!missing.contains(i)) Store.files(context).markDone(batch.get(i).id);
                }
                for (int i : missing) {
                    if (cancelled.getAsBoolean()) break;
                    Media m = batch.get(i);
                    int number = start + i + 1;
                    try {
                        send(context, server, m, number, found.size(), cancelled);
                        Store.files(context).markDone(m.id);
                        sent++;
                    } catch (Server.Refused e) {
                        if (e.status == 401 || e.status == 403 || e.status == 507) throw e;
                        failed++;
                        problem = m.path + ": " + e.getMessage();
                    } catch (SecurityException | java.io.FileNotFoundException e) {
                        failed++; // deleted or no longer readable since it was found
                        problem = m.path + ": cannot be read";
                    }
                }
            }
            if (cancelled.getAsBoolean()) retry = true;
            else if (!found.isEmpty()) checkedIn(context, pairing);
        } catch (Server.Cancelled e) {
            retry = true;
        } catch (Server.Refused e) {
            problem = e.getMessage();
            retry = e.status != 401;
        } catch (IOException e) {
            problem = "Could not reach the server. Are you on your home Wi-Fi? (" + e.getMessage() + ")";
            retry = true;
        } catch (RuntimeException e) {
            problem = "Backup stopped: " + e.getMessage();
        } finally {
            String result = sent + (sent == 1 ? " file" : " files") + " sent"
                    + (failed > 0 ? ", " + failed + " failed" : "")
                    + (retry ? ", to be continued" : "")
                    + (problem != null ? "\n" + problem : "");
            Store.prefs(context).edit().putString("result", result).putLong("when", System.currentTimeMillis()).apply();
            status = "";
            running = false;
            busy.set(false);
        }
        return !retry;
    }

    /**
     * Tells the server, once, which phone holds this pairing, so that it keeps
     * the same folder if the phone connects again. Nothing is sent otherwise.
     */
    private static void checkIn(Context context, String pairing) {
        if (pairing.equals(Store.prefs(context).getString("known", ""))) return;
        try {
            Store.server(context).missing(new ArrayList<>());
            checkedIn(context, pairing);
        } catch (IOException e) {
            // Away from home: tried again next time.
        }
    }

    private static void checkedIn(Context context, String pairing) {
        Store.prefs(context).edit().putString("known", pairing).apply();
    }

    private static void send(Context context, Server server, Media m, int number, int total, BooleanSupplier cancelled)
            throws IOException {
        ContentResolver resolver = context.getContentResolver();
        Uri uri = m.uri;
        // Without this, Android removes the place a photo was taken.
        if (m.image && granted(context, Manifest.permission.ACCESS_MEDIA_LOCATION)) {
            uri = MediaStore.setRequireOriginal(uri);
        }
        final Uri source = uri;
        long size;
        try (ParcelFileDescriptor file = resolver.openFileDescriptor(source, "r")) {
            if (file == null) throw new java.io.FileNotFoundException(m.path);
            size = file.getStatSize();
        }
        if (size <= 0) size = m.size;
        final String label = "Sending " + number + " of " + total + "\n" + m.path;
        status = label;
        server.upload(new Server.Item(m.path, size, m.modified), offset -> {
            ParcelFileDescriptor file = resolver.openFileDescriptor(source, "r");
            if (file == null) throw new java.io.FileNotFoundException(m.path);
            FileInputStream in = new ParcelFileDescriptor.AutoCloseInputStream(file);
            in.getChannel().position(offset);
            return (InputStream) in;
        }, new Server.Progress() {
            @Override
            public void sent(long bytes, long all) {
                status = label + "\n" + (all > 0 ? bytes * 100 / all : 100) + "%";
            }

            @Override
            public boolean cancelled() {
                return cancelled.getAsBoolean();
            }
        });
    }
}
