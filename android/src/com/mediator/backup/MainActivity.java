package com.mediator.backup;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import android.provider.Settings;
import android.text.InputType;
import android.text.format.DateUtils;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;

import com.mediator.backup.core.Server;

import java.util.ArrayList;
import java.util.List;

/** The only screen: connect once, then choose what to back up. */
public final class MainActivity extends Activity {
    private final Handler handler = new Handler(Looper.getMainLooper());
    private LinearLayout page;
    private TextView status;
    private Button now, battery;
    private AlertDialog asking;

    private final Runnable refresh = new Runnable() {
        @Override
        public void run() {
            showStatus();
            handler.postDelayed(this, 1000);
        }
    };

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        ScrollView scroll = new ScrollView(this);
        page = new LinearLayout(this);
        page.setOrientation(LinearLayout.VERTICAL);
        int space = px(20);
        page.setPadding(space, space, space, space);
        scroll.addView(page);
        // Keeps clear of the status and navigation bars.
        scroll.setFitsSystemWindows(true);
        setContentView(scroll);
        draw();
        if (saved == null) takeInvite(getIntent());
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        takeInvite(intent);
    }

    @Override
    protected void onResume() {
        super.onResume();
        handler.post(refresh);
    }

    @Override
    protected void onPause() {
        handler.removeCallbacks(refresh);
        super.onPause();
    }

    private int px(int dp) {
        return Math.round(dp * getResources().getDisplayMetrics().density);
    }

    private <T extends View> T add(T view, int above) {
        LinearLayout.LayoutParams p = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        p.topMargin = px(above);
        page.addView(view, p);
        return view;
    }

    private TextView text(String value, int size, int above) {
        TextView t = new TextView(this);
        t.setText(value);
        t.setTextSize(size);
        return add(t, above);
    }

    private Button button(String label, Runnable run, int above) {
        Button b = new Button(this);
        b.setText(label);
        b.setAllCaps(false);
        b.setOnClickListener(v -> run.run());
        return add(b, above);
    }

    private void draw() {
        page.removeAllViews();
        status = null;
        text("MEDIA-TOR Backup", 24, 0);
        if (Store.paired(this)) drawHome();
        else drawConnect();
    }

    // --- Connecting from a scanned code ---

    /**
     * Handles a "mediator://pair" link. Any web page can open such a link, so
     * nothing happens until the person agrees, seeing which server it is.
     */
    private void takeInvite(Intent intent) {
        Uri data = intent.getData();
        if (data == null || !"mediator".equals(data.getScheme())
                // Reopening the app from the recent list repeats the old link.
                || (intent.getFlags() & Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) != 0) {
            return;
        }
        if (asking != null) asking.dismiss();
        Server.Invite invite;
        try {
            invite = Server.Invite.parse(data.getEncodedQuery());
        } catch (IllegalArgumentException e) {
            tell("Cannot use this link", "It is incomplete. Show a new code on the web page and scan it again.");
            return;
        }
        String where = shown(invite.addresses.get(0));
        String title = "Connect this phone?";
        String message = "Your photos, videos and music will be copied to the server at " + where + ".";
        String yes = "Connect";
        if (Store.paired(this)) {
            SharedPreferences p = Store.prefs(this);
            if (invite.fingerprint.equals(p.getString("fingerprint", ""))) {
                title = "Connect again?";
                message = "This phone is already connected to this server, at " + where + ".";
                yes = "Connect again";
            } else {
                title = "Switch to another server?";
                message = "This phone now backs up to " + shown(p.getString("address", "")) + ". If you switch, your photos, "
                        + "videos and music go to a different server, at " + where + ".";
                yes = "Switch server";
            }
        }
        message += "\n\nContinue only if you just scanned this code from your own MEDIA-TOR page.\n\nName for this phone:";
        EditText name = new EditText(this);
        name.setSingleLine(true);
        name.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        name.setText(Store.prefs(this).getString("name", Build.MODEL));
        LinearLayout box = new LinearLayout(this);
        box.setPadding(px(20), 0, px(20), 0);
        box.addView(name, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        asking = new AlertDialog.Builder(this)
                .setTitle(title)
                .setMessage(message)
                .setView(box)
                .setNegativeButton("Cancel", null)
                .setPositiveButton(yes, (d, which) -> connect(invite, name.getText().toString()))
                .show();
    }

    private void connect(Server.Invite invite, String name) {
        asking = new AlertDialog.Builder(this).setMessage("Connecting…").setCancelable(false).show();
        new Thread(() -> {
            try {
                Server.Pairing pairing = Server.pair(invite, name, Store.identity(getApplicationContext()));
                paired(pairing);
            } catch (Exception e) {
                handler.post(() -> {
                    if (isDestroyed()) return;
                    asking.dismiss();
                    tell("Could not connect", e.getMessage()
                            + "\n\nCheck that the phone is on the same Wi-Fi as the server, then scan a new code.");
                });
            }
        }).start();
    }

    /** Keeps a new pairing. Called away from the screen's thread. */
    private void paired(Server.Pairing pairing) {
        Store.savePairing(getApplicationContext(), pairing);
        Jobs.schedule(getApplicationContext());
        handler.post(() -> {
            if (isDestroyed()) return;
            if (asking != null) asking.dismiss();
            draw();
            askPermissions();
        });
    }

    private void tell(String title, String message) {
        asking = new AlertDialog.Builder(this).setTitle(title).setMessage(message).setPositiveButton("OK", null).show();
    }

    private static String shown(String address) {
        return address.replace("https://", "");
    }

    // --- Connecting by typing ---

    private EditText field(String label, String hint, int type) {
        text(label, 14, 16);
        EditText e = new EditText(this);
        e.setHint(hint);
        e.setSingleLine(true);
        e.setInputType(type);
        return add(e, 0);
    }

    private void drawConnect() {
        text("In the MEDIA-TOR web page open Backups and press “Show pairing code”. Scan the square with your camera, "
                + "or type what it shows here.", 15, 12);
        int plain = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS;
        EditText address = field("Server address", "192.168.1.20:8444", plain | InputType.TYPE_TEXT_VARIATION_URI);
        address.setText(Store.prefs(this).getString("address", "").replace("https://", ""));
        EditText code = field("Pairing code", "XXXX-XXXX-XXXX", plain | InputType.TYPE_TEXT_FLAG_CAP_CHARACTERS | InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD);
        EditText name = field("Name for this phone", Build.MODEL, plain);
        name.setText(Build.MODEL);
        TextView problem = new TextView(this);
        Button connect = new Button(this);
        connect.setText("Connect");
        connect.setAllCaps(false);
        add(connect, 16);
        add(problem, 8);
        connect.setOnClickListener(v -> {
            connect.setEnabled(false);
            problem.setText("Connecting…");
            String a = address.getText().toString(), c = code.getText().toString(), n = name.getText().toString();
            new Thread(() -> {
                try {
                    paired(Server.pair(a, c, n, Store.identity(getApplicationContext())));
                } catch (Exception e) {
                    handler.post(() -> {
                        connect.setEnabled(true);
                        problem.setText("Could not connect: " + e.getMessage());
                    });
                }
            }).start();
        });
    }

    // --- Connected ---

    private void toggle(String key, String label) {
        Switch s = new Switch(this);
        s.setText(label);
        s.setTextSize(16);
        s.setChecked(Store.enabled(this, key));
        s.setOnCheckedChangeListener((view, on) -> {
            Store.prefs(this).edit().putBoolean(key, on).apply();
            Jobs.schedule(this);
            if (on) askPermissions();
        });
        add(s, 12);
    }

    private void drawHome() {
        SharedPreferences p = Store.prefs(this);
        text("Connected to " + p.getString("address", "").replace("https://", "") + " as " + p.getString("user", "")
                + "\nFolder: Phone backup / " + p.getString("name", ""), 14, 8);
        status = text("", 15, 16);
        now = button("Back up now", () -> {
            if (BackupService.active) BackupService.stop.set(true);
            else {
                askPermissions();
                startForegroundService(new Intent(this, BackupService.class));
            }
        }, 8);
        button("Browse and download files", () -> startActivity(new Intent(this, FilesActivity.class)), 8);
        text("What to back up", 18, 20);
        toggle("photos", "Photos");
        toggle("videos", "Videos");
        toggle("audio", "Music and audio");
        text("When", 18, 20);
        toggle("wifi", "Only on Wi-Fi");
        toggle("charging", "Only while charging");
        text("Android may delay backups to save battery. Allowing this app to ignore battery limits helps.", 14, 20);
        battery = button("Allow background backup", () -> startActivity(new Intent(
                Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName()))), 4);
        button("App permissions", () -> startActivity(new Intent(
                Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:" + getPackageName()))), 8);
        button("Disconnect", () -> new AlertDialog.Builder(this)
                .setTitle("Disconnect this phone?")
                .setMessage("Backups stop. Files already sent stay on the server. Remove the phone in the web page too.")
                .setNegativeButton("Cancel", null)
                .setPositiveButton("Disconnect", (d, which) -> {
                    BackupService.stop.set(true);
                    Store.unpair(this);
                    Jobs.schedule(this);
                    draw();
                }).show(), 8);
        showStatus();
    }

    private void showStatus() {
        if (status == null) return;
        SharedPreferences p = Store.prefs(this);
        List<String> lines = new ArrayList<>();
        if (Backup.running) {
            lines.add(Backup.status);
        } else if (p.contains("when")) {
            lines.add("Last backup " + DateUtils.getRelativeTimeSpanString(p.getLong("when", 0)));
            lines.add(p.getString("result", ""));
        } else {
            lines.add("Nothing backed up yet.");
        }
        for (String kind : new String[]{"photos", "videos", "audio"}) {
            if (Store.enabled(this, kind) && !Backup.granted(this, Backup.permissionFor(kind))) {
                lines.add("No permission to read " + (kind.equals("audio") ? "music" : kind) + ". Tap App permissions.");
            }
        }
        status.setText(String.join("\n", lines));
        now.setText(BackupService.active ? "Stop" : "Back up now");
        boolean unrestricted = getSystemService(PowerManager.class).isIgnoringBatteryOptimizations(getPackageName());
        battery.setEnabled(!unrestricted);
        battery.setText(unrestricted ? "Background backup allowed" : "Allow background backup");
    }

    private void askPermissions() {
        List<String> needed = new ArrayList<>();
        for (String kind : new String[]{"photos", "videos", "audio"}) {
            String permission = Backup.permissionFor(kind);
            if (Store.enabled(this, kind) && !Backup.granted(this, permission) && !needed.contains(permission)) needed.add(permission);
        }
        if (Store.enabled(this, "photos") && !Backup.granted(this, Manifest.permission.ACCESS_MEDIA_LOCATION)) {
            needed.add(Manifest.permission.ACCESS_MEDIA_LOCATION);
        }
        if (Build.VERSION.SDK_INT >= 33 && !Backup.granted(this, Manifest.permission.POST_NOTIFICATIONS)) {
            needed.add(Manifest.permission.POST_NOTIFICATIONS);
        }
        if (!needed.isEmpty()) requestPermissions(needed.toArray(new String[0]), 1);
    }
}
