package com.mediator.backup;

import android.Manifest;
import android.app.Activity;
import android.app.DownloadManager;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Typeface;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.InputType;
import android.text.TextUtils;
import android.text.format.DateUtils;
import android.text.format.Formatter;
import android.util.LruCache;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.inputmethod.EditorInfo;
import android.widget.BaseAdapter;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;

import com.mediator.backup.core.Server;

import java.io.IOException;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.regex.Pattern;

/** The server's files: browse, search, choose and download. */
public final class FilesActivity extends Activity {
    private static final Pattern PICTURE = Pattern.compile("(?i).*\\.(jpe?g|png|gif)");

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final ExecutorService loading = Executors.newSingleThreadExecutor();
    private final ExecutorService pictures = Executors.newFixedThreadPool(3);
    private final LruCache<String, Bitmap> thumbnails = new LruCache<String, Bitmap>(12 << 20) {
        @Override
        protected int sizeOf(String key, Bitmap value) {
            return value.getByteCount();
        }
    };
    private final Set<String> asked = new HashSet<>();
    private final Map<String, Server.Entry> chosen = new LinkedHashMap<>();
    private final List<Server.Entry> shown = new ArrayList<>();

    private volatile Server server;
    private String folder = "", query = "";
    private boolean all;
    private int latest; // only the latest answer is shown

    private TextView title, note, empty, progress;
    private EditText search;
    private Button download, everything, cancel;
    private final Rows rows = new Rows();

    private final Runnable refresh = new Runnable() {
        @Override
        public void run() {
            showProgress();
            handler.postDelayed(this, 700);
        }
    };

    private int px(int dp) {
        return Math.round(dp * getResources().getDisplayMetrics().density);
    }

    private static LinearLayout.LayoutParams wide() {
        return new LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
    }

    private TextView text(LinearLayout into, int size) {
        TextView t = new TextView(this);
        t.setTextSize(size);
        into.addView(t, wide());
        return t;
    }

    private Button button(LinearLayout into, String label, Runnable run) {
        Button b = new Button(this);
        b.setText(label);
        b.setAllCaps(false);
        b.setOnClickListener(v -> run.run());
        into.addView(b, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
        return b;
    }

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        if (!Store.paired(this)) {
            finish();
            return;
        }
        if (saved != null) folder = saved.getString("folder", "");
        LinearLayout page = new LinearLayout(this);
        page.setOrientation(LinearLayout.VERTICAL);
        page.setPadding(px(16), px(12), px(16), px(8));
        page.setFitsSystemWindows(true);

        title = text(page, 20);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        search = new EditText(this);
        search.setHint("Search");
        search.setSingleLine(true);
        search.setInputType(InputType.TYPE_CLASS_TEXT);
        search.setImeOptions(EditorInfo.IME_ACTION_SEARCH);
        search.setOnEditorActionListener((view, action, event) -> {
            query = search.getText().toString().trim();
            load();
            return true;
        });
        page.addView(search, wide());
        note = text(page, 13);
        empty = text(page, 15);
        empty.setPadding(0, px(16), 0, px(16));

        ListView list = new ListView(this);
        list.setAdapter(rows);
        list.setOnItemClickListener((parent, view, position, id) -> {
            Server.Entry e = shown.get(position);
            if (e.dir) open(e.path);
            else toggle(e);
        });
        page.addView(list, new LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1));

        progress = text(page, 14);
        LinearLayout actions = new LinearLayout(this);
        download = button(actions, "Download", () -> start(new ArrayList<>(chosen.values())));
        everything = button(actions, "Download all here", () -> {
            List<Server.Entry> here = new ArrayList<>();
            here.add(new Server.Entry(folder.substring(folder.lastIndexOf('/') + 1), folder, true, 0, 0));
            start(here);
        });
        page.addView(actions, wide());
        LinearLayout more = new LinearLayout(this);
        cancel = button(more, "Stop downloading", () -> DownloadService.stop.set(true));
        button(more, "Open Downloads", () -> startActivity(new Intent(DownloadManager.ACTION_VIEW_DOWNLOADS)));
        page.addView(more, wide());
        setContentView(page);
        load();
    }

    @Override
    protected void onSaveInstanceState(Bundle out) {
        super.onSaveInstanceState(out);
        out.putString("folder", folder);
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

    @Override
    protected void onDestroy() {
        loading.shutdownNow();
        pictures.shutdownNow();
        super.onDestroy();
    }

    /** Back leaves a search, then goes up a folder, then closes. */
    @Override
    @SuppressWarnings("deprecation")
    public void onBackPressed() {
        if (!query.isEmpty()) {
            query = "";
            search.setText("");
            load();
        } else if (!folder.isEmpty()) {
            open(folder.substring(0, Math.max(0, folder.lastIndexOf('/'))));
        } else {
            super.onBackPressed();
        }
    }

    private void open(String path) {
        folder = path;
        query = "";
        search.setText("");
        load();
    }

    private void load() {
        int mine = ++latest;
        String wanted = folder, words = query;
        shown.clear();
        chosen.clear();
        rows.notifyDataSetChanged();
        empty.setVisibility(View.VISIBLE);
        empty.setText("Loading…");
        showButtons();
        loading.execute(() -> {
            try {
                if (server == null) server = Store.server(getApplicationContext());
                Server.Listing l = words.isEmpty() ? server.list(wanted) : server.search(words);
                handler.post(() -> {
                    if (mine == latest && !isDestroyed()) show(l);
                });
            } catch (IOException e) {
                server = null; // found anew next time
                String why = e instanceof Server.Refused && ((Server.Refused) e).status == 404 && e.getMessage().contains("404")
                        ? "The server is an older version that cannot send files. Upgrade it."
                        : "Could not list the files. Are you on your home Wi-Fi?\n" + e.getMessage();
                handler.post(() -> {
                    if (mine != latest || isDestroyed()) return;
                    empty.setText(why + "\n\nTap here to try again.");
                    empty.setOnClickListener(v -> load());
                });
            }
        });
    }

    private void show(Server.Listing l) {
        all = l.all;
        shown.addAll(l.entries);
        rows.notifyDataSetChanged();
        String top = all ? "All files" : "My backup";
        title.setText(!query.isEmpty() ? "Search results" : folder.isEmpty() ? top : folder.substring(folder.lastIndexOf('/') + 1));
        note.setText(!query.isEmpty() ? "" : !folder.isEmpty() ? top + " / " + folder.replace("/", " / ")
                : all ? "" : "Only this phone's backup is shown. To reach all your files, change “Can download” for this phone "
                + "on the server's Backups page.");
        note.setVisibility(note.length() > 0 ? View.VISIBLE : View.GONE);
        empty.setOnClickListener(null);
        empty.setText(l.truncated ? "Not everything is listed. Search, or open a folder."
                : query.isEmpty() ? "Nothing here yet." : "Nothing found.");
        empty.setVisibility(l.entries.isEmpty() || l.truncated ? View.VISIBLE : View.GONE);
        showButtons();
    }

    private void toggle(Server.Entry e) {
        if (chosen.remove(e.path) == null) chosen.put(e.path, e);
        rows.notifyDataSetChanged();
        showButtons();
    }

    private void showButtons() {
        download.setText(chosen.isEmpty() ? "Download" : "Download " + chosen.size());
        download.setEnabled(!chosen.isEmpty() && !DownloadService.active);
        everything.setEnabled(query.isEmpty() && !shown.isEmpty() && !DownloadService.active);
    }

    private void showProgress() {
        progress.setText(DownloadService.status);
        progress.setVisibility(DownloadService.status.isEmpty() ? View.GONE : View.VISIBLE);
        cancel.setEnabled(DownloadService.active);
        showButtons();
    }

    private void start(List<Server.Entry> entries) {
        if (!DownloadService.choose(entries)) return;
        if (Build.VERSION.SDK_INT >= 33 && !Backup.granted(this, Manifest.permission.POST_NOTIFICATIONS)) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 2);
        }
        startForegroundService(new Intent(this, DownloadService.class));
        chosen.clear();
        rows.notifyDataSetChanged();
        showButtons();
    }

    // --- The list ---

    private void fetchPicture(Server.Entry e) {
        String key = e.path + e.modified;
        if (!asked.add(key)) return;
        pictures.execute(() -> {
            Server s = server;
            if (s == null) return;
            try {
                byte[] raw = s.thumbnail(e.path);
                Bitmap picture = BitmapFactory.decodeByteArray(raw, 0, raw.length);
                if (picture == null) return;
                handler.post(() -> {
                    thumbnails.put(key, picture);
                    rows.notifyDataSetChanged();
                });
            } catch (IOException ignored) {
                // The plain icon stays.
            }
        });
    }

    private final class Rows extends BaseAdapter {
        @Override
        public int getCount() {
            return shown.size();
        }

        @Override
        public Object getItem(int position) {
            return shown.get(position);
        }

        @Override
        public long getItemId(int position) {
            return position;
        }

        @Override
        public View getView(int position, View old, ViewGroup parent) {
            LinearLayout row = (LinearLayout) old;
            if (row == null) {
                row = new LinearLayout(FilesActivity.this);
                row.setGravity(Gravity.CENTER_VERTICAL);
                row.setPadding(0, px(6), 0, px(6));
                CheckBox box = new CheckBox(FilesActivity.this);
                box.setFocusable(false); // so that tapping the row still works
                row.addView(box);
                ImageView picture = new ImageView(FilesActivity.this);
                picture.setScaleType(ImageView.ScaleType.CENTER_CROP);
                row.addView(picture, new LinearLayout.LayoutParams(px(44), px(44)));
                LinearLayout words = new LinearLayout(FilesActivity.this);
                words.setOrientation(LinearLayout.VERTICAL);
                words.setPadding(px(12), 0, 0, 0);
                TextView name = text(words, 16);
                name.setMaxLines(2);
                name.setEllipsize(TextUtils.TruncateAt.MIDDLE);
                text(words, 12);
                row.addView(words, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
            }
            Server.Entry e = shown.get(position);
            CheckBox box = (CheckBox) row.getChildAt(0);
            box.setOnClickListener(null);
            box.setChecked(chosen.containsKey(e.path));
            box.setContentDescription("Choose " + e.name);
            box.setOnClickListener(v -> toggle(e));
            ImageView picture = (ImageView) row.getChildAt(1);
            Bitmap small = thumbnails.get(e.path + e.modified);
            if (small != null) {
                picture.setImageBitmap(small);
            } else {
                picture.setImageResource(e.dir ? android.R.drawable.ic_menu_agenda : android.R.drawable.ic_menu_save);
                if (!e.dir && PICTURE.matcher(e.name).matches()) {
                    picture.setImageResource(android.R.drawable.ic_menu_gallery);
                    fetchPicture(e);
                }
            }
            LinearLayout words = (LinearLayout) row.getChildAt(2);
            ((TextView) words.getChildAt(0)).setText(e.name);
            int slash = e.path.lastIndexOf('/');
            String details = e.dir ? "Folder" : Formatter.formatShortFileSize(FilesActivity.this, e.size) + " · "
                    + DateUtils.formatDateTime(FilesActivity.this, e.modified, DateUtils.FORMAT_SHOW_DATE | DateUtils.FORMAT_SHOW_YEAR);
            if (!query.isEmpty() && slash > 0) details += " · in " + e.path.substring(0, slash);
            ((TextView) words.getChildAt(1)).setText(details);
            return row;
        }
    }
}
