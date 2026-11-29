package com.mediator.backup;

import android.content.ContentResolver;
import android.content.ContentUris;
import android.content.ContentValues;
import android.content.Context;
import android.database.Cursor;
import android.net.Uri;
import android.provider.MediaStore;
import android.webkit.MimeTypeMap;

import com.mediator.backup.core.Names;
import com.mediator.backup.core.Server;

import java.io.IOException;
import java.io.OutputStream;
import java.util.Locale;

/**
 * Saves files from the server in the phone's Downloads, under MEDIA-TOR. It
 * needs no permission, and never overwrites: Android gives a second file of the
 * same name a number.
 */
final class Downloads {
    /** Where downloads go. The backup leaves this folder alone. */
    static final String FOLDER = "Download/MEDIA-TOR/";

    private Downloads() {
    }

    /**
     * Saves file at to, a path below the downloads folder. Returns false if it
     * was there already.
     */
    static boolean save(Context context, Server server, Server.Entry file, String to, Server.Progress progress)
            throws IOException {
        int slash = to.lastIndexOf('/');
        StringBuilder folder = new StringBuilder(FOLDER);
        if (slash > 0) {
            String cleaned = Names.path(to.substring(0, slash) + "/", "x");
            folder.append(cleaned, 0, cleaned.length() - 1); // without the "x"
        }
        String name = Names.path(null, to.substring(slash + 1));
        String relative = folder.toString();

        ContentResolver resolver = context.getContentResolver();
        Uri collection = MediaStore.Downloads.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY);
        // Fetched before, and still there?
        String id = "get:" + file.path + ":" + file.size + ":" + file.modified;
        if (Store.files(context).isDone(id) && exists(resolver, collection, relative, name, file.size)) return false;

        ContentValues values = new ContentValues();
        values.put(MediaStore.MediaColumns.DISPLAY_NAME, name);
        values.put(MediaStore.MediaColumns.RELATIVE_PATH, relative);
        values.put(MediaStore.MediaColumns.MIME_TYPE, typeOf(name));
        values.put(MediaStore.MediaColumns.IS_PENDING, 1); // hidden until complete
        Uri made;
        try {
            made = resolver.insert(collection, values);
        } catch (IllegalArgumentException | IllegalStateException e) {
            throw new IOException("the phone would not accept this file name");
        }
        if (made == null) throw new IOException("the file could not be made");
        boolean complete = false;
        try {
            try (OutputStream out = resolver.openOutputStream(made)) {
                if (out == null) throw new IOException("the file could not be opened");
                server.download(file, out, progress);
            }
            ContentValues done = new ContentValues();
            done.put(MediaStore.MediaColumns.IS_PENDING, 0);
            resolver.update(made, done, null, null);
            complete = true;
        } finally {
            if (!complete) resolver.delete(made, null, null);
        }
        Store.files(context).markDone(id);
        return true;
    }

    private static boolean exists(ContentResolver resolver, Uri collection, String folder, String name, long size) {
        try (Cursor c = resolver.query(collection, new String[]{MediaStore.MediaColumns._ID},
                MediaStore.MediaColumns.RELATIVE_PATH + "=? AND " + MediaStore.MediaColumns.DISPLAY_NAME + "=? AND "
                        + MediaStore.MediaColumns.SIZE + "=?",
                new String[]{folder, name, String.valueOf(size)}, null)) {
            return c != null && c.moveToFirst();
        }
    }

    private static String typeOf(String name) {
        int dot = name.lastIndexOf('.');
        String type = dot < 0 ? null
                : MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
        return type != null ? type : "application/octet-stream";
    }
}
