package com.mediator.backup;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** Sets the automatic backup up again after a restart or an update. */
public final class StartReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        String action = intent.getAction();
        if (Intent.ACTION_BOOT_COMPLETED.equals(action) || Intent.ACTION_MY_PACKAGE_REPLACED.equals(action)) {
            Jobs.schedule(context);
        }
    }
}
