package com.mediator.backup;

import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;
import android.provider.MediaStore;

import java.util.concurrent.TimeUnit;

/**
 * Asks Android to run the backup: soon after new media appears, and every few
 * hours in case that was missed. Android decides the exact moment.
 */
final class Jobs {
    static final int REGULAR = 1;
    static final int NEW_MEDIA = 2;

    private Jobs() {
    }

    private static JobInfo.Builder job(Context context, int id) {
        return new JobInfo.Builder(id, new ComponentName(context, BackupJob.class))
                // "Unmetered" is Wi-Fi that does not count against a data plan.
                .setRequiredNetworkType(Store.enabled(context, "wifi") ? JobInfo.NETWORK_TYPE_UNMETERED : JobInfo.NETWORK_TYPE_ANY)
                .setRequiresCharging(Store.enabled(context, "charging"));
    }

    static void schedule(Context context) {
        JobScheduler scheduler = context.getSystemService(JobScheduler.class);
        if (!Store.paired(context)) {
            scheduler.cancelAll();
            return;
        }
        scheduler.schedule(job(context, REGULAR)
                .setPeriodic(TimeUnit.HOURS.toMillis(3))
                .setPersisted(true)
                .build());
        watchForMedia(context);
    }

    static void watchForMedia(Context context) {
        if (!Store.paired(context)) return;
        JobInfo.Builder watch = job(context, NEW_MEDIA)
                // Waits for a burst of photos to finish.
                .setTriggerContentUpdateDelay(TimeUnit.SECONDS.toMillis(30))
                .setTriggerContentMaxDelay(TimeUnit.MINUTES.toMillis(10));
        for (android.net.Uri uri : new android.net.Uri[]{
                MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI,
                MediaStore.Audio.Media.EXTERNAL_CONTENT_URI}) {
            watch.addTriggerContentUri(new JobInfo.TriggerContentUri(uri,
                    JobInfo.TriggerContentUri.FLAG_NOTIFY_FOR_DESCENDANTS));
        }
        context.getSystemService(JobScheduler.class).schedule(watch.build());
    }
}
