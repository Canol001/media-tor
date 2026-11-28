package com.mediator.backup;

import android.app.job.JobParameters;
import android.app.job.JobService;

import java.util.concurrent.atomic.AtomicBoolean;

/** The automatic backup. Android may stop it at any time; it continues later. */
public final class BackupJob extends JobService {
    private final java.util.Map<Integer, AtomicBoolean> stops = new java.util.HashMap<>();

    @Override
    public boolean onStartJob(JobParameters params) {
        AtomicBoolean stop = new AtomicBoolean();
        stops.put(params.getJobId(), stop);
        new Thread(() -> {
            boolean complete = Backup.run(getApplicationContext(), stop::get);
            if (stop.get()) return; // onStopJob has already answered
            // The watch for new media works once, so it is set again. Doing so
            // while it still runs would cancel it.
            boolean watching = params.getJobId() == Jobs.NEW_MEDIA;
            jobFinished(params, !complete && !watching);
            if (watching) Jobs.watchForMedia(getApplicationContext());
        }, "backup").start();
        return true;
    }

    @Override
    public boolean onStopJob(JobParameters params) {
        AtomicBoolean stop = stops.get(params.getJobId());
        if (stop != null) stop.set(true);
        return true; // try again later
    }
}
