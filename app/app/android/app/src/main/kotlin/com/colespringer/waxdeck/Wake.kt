package com.colespringer.waxdeck

import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.ComponentName
import android.content.Context
import android.os.Handler
import android.os.Looper
import io.flutter.plugin.common.MethodChannel

// Runs the app for a moment and tells it so. Android freezes one in the
// background some ten seconds after its last transfer ends, so a download
// that waits for its server, for wifi or for a charger would wait for the app
// to be opened. Told, because its own timers stand still while the device
// sleeps, which a job's delay does not. A job of the system's and not
// WorkManager's, which starts its work in a process that still lives by
// itself: Android 15 leaves such a process without a network.
class Wake : JobService() {
    override fun onStartJob(parameters: JobParameters): Boolean {
        // A process started for the job alone has no app to tell.
        val app = app ?: return false
        val through = { jobFinished(parameters, false) }
        val answer = object : MethodChannel.Result {
            override fun success(result: Any?) = through()
            override fun error(code: String, message: String?, details: Any?) = through()
            override fun notImplemented() = through()
        }
        app.invokeMethod("woke", KINDS[FIRST - parameters.jobId], answer)
        // One closed since never answers. One that runs gives a server forty seconds.
        Handler(Looper.getMainLooper()).postDelayed(through, 60_000)
        return true
    }

    // Not again by itself: the app asks for another where it still waits.
    override fun onStopJob(parameters: JobParameters): Boolean = false

    companion object {
        // What the app may be woken for, by its own names for it (WakeFor).
        // A job each, numbered down from below zero, where WorkManager has
        // none of its own: the next one asked for takes the place of the last
        // of its kind, and none of another's.
        private val KINDS = listOf("retry", "wifi", "charger", "reading")
        private const val FIRST = -1

        // The app, where this process has one.
        var app: MethodChannel? = null

        fun after(context: Context, what: String, seconds: Long) {
            val network =
                if (what == "wifi") JobInfo.NETWORK_TYPE_UNMETERED else JobInfo.NETWORK_TYPE_ANY
            val job = JobInfo.Builder(
                FIRST - KINDS.indexOf(what),
                ComponentName(context, Wake::class.java),
            )
                .setMinimumLatency(seconds * 1_000)
                .setRequiredNetworkType(network)
                .setRequiresCharging(what == "charger")
                .build()
            context.getSystemService(JobScheduler::class.java).schedule(job)
        }
    }
}
