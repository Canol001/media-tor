package com.mediator.backup;

import android.content.ContentValues;
import android.content.Context;
import android.content.SharedPreferences;
import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.database.sqlite.SQLiteOpenHelper;
import android.provider.Settings;

import com.mediator.backup.core.Server;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.List;

/**
 * Settings, the pairing, and which files are already backed up. All of it is
 * private to this app.
 */
final class Store extends SQLiteOpenHelper {
    private static Store instance;

    static synchronized Store files(Context context) {
        if (instance == null) instance = new Store(context.getApplicationContext());
        return instance;
    }

    private Store(Context context) {
        super(context, "backup.db", null, 1);
    }

    @Override
    public void onCreate(SQLiteDatabase db) {
        db.execSQL("CREATE TABLE done (id TEXT PRIMARY KEY)");
    }

    @Override
    public void onUpgrade(SQLiteDatabase db, int from, int to) {
    }

    boolean isDone(String id) {
        try (Cursor c = getReadableDatabase().query("done", new String[]{"id"}, "id=?", new String[]{id}, null, null, null)) {
            return c.moveToFirst();
        }
    }

    void markDone(String id) {
        ContentValues v = new ContentValues();
        v.put("id", id);
        getWritableDatabase().insertWithOnConflict("done", null, v, SQLiteDatabase.CONFLICT_IGNORE);
    }

    void forgetAll() {
        getWritableDatabase().delete("done", null, null);
    }

    // --- Settings ---

    static SharedPreferences prefs(Context context) {
        return context.getSharedPreferences("settings", Context.MODE_PRIVATE);
    }

    static boolean paired(Context context) {
        return prefs(context).getString("token", null) != null;
    }

    /**
     * The paired server, at whichever of its addresses answers now: the number
     * a home router gives it can change. Needs the network.
     */
    static Server server(Context context) throws IOException {
        SharedPreferences p = prefs(context);
        String fingerprint = p.getString("fingerprint", "");
        List<String> addresses = new ArrayList<>();
        addresses.add(p.getString("address", "")); // the one that worked last
        for (String a : p.getString("addresses", "").split("\n")) {
            if (!a.isEmpty() && !addresses.contains(a)) addresses.add(a);
        }
        String found = Server.find(addresses, fingerprint);
        p.edit().putString("address", found).apply();
        return new Server(found, fingerprint, p.getString("token", "")).identify(deviceMark(context));
    }

    /**
     * A number that stays the same for this phone and app, even after the app is
     * removed and installed again. Android's own is scrambled before use.
     */
    static String deviceMark(Context context) {
        String own = Settings.Secure.getString(context.getContentResolver(), Settings.Secure.ANDROID_ID);
        if (own == null || own.isEmpty()) return "";
        try {
            byte[] sum = MessageDigest.getInstance("SHA-256")
                    .digest(("MEDIA-TOR\n" + own).getBytes(StandardCharsets.UTF_8));
            StringBuilder out = new StringBuilder(64);
            for (byte b : sum) out.append(Character.forDigit((b >> 4) & 15, 16)).append(Character.forDigit(b & 15, 16));
            return out.toString();
        } catch (NoSuchAlgorithmException e) {
            return "";
        }
    }

    static Server.Identity identity(Context context) {
        SharedPreferences p = prefs(context);
        return new Server.Identity(deviceMark(context), p.getString("token", ""), p.getString("fingerprint", ""));
    }

    static void savePairing(Context context, Server.Pairing pairing) {
        // Another server, or the same one paired anew, starts afresh: what was
        // sent before is asked about again rather than assumed.
        files(context).forgetAll();
        prefs(context).edit()
                .putString("address", pairing.address)
                .putString("addresses", String.join("\n", pairing.addresses))
                .putString("fingerprint", pairing.fingerprint)
                .putString("token", pairing.token)
                .putString("name", pairing.name)
                .putString("user", pairing.user)
                .remove("result").remove("when")
                .apply();
    }

    static void unpair(Context context) {
        prefs(context).edit().remove("token").remove("fingerprint").apply();
        files(context).forgetAll();
    }

    static boolean enabled(Context context, String key) {
        // Everything is on to begin with, except waiting for the charger.
        return prefs(context).getBoolean(key, !key.equals("charging"));
    }
}
