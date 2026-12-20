
#if defined(__linux__)
#include <errno.h>
#include <pthread.h>
struct qqtjs_timeout_event {
    uc_engine *uc;
    pthread_mutex_t mutex;
    pthread_cond_t condition;
    struct timespec deadline;
    QemuThread thread;
    bool completed;
};
static void *qqtjs_timeout_wait(void *argument)
{
    struct qqtjs_timeout_event *event = argument;
    pthread_mutex_lock(&event->mutex);
    while (!event->completed) {
        int rc = pthread_cond_timedwait(&event->condition, &event->mutex,
                                        &event->deadline);
        if (rc == ETIMEDOUT || (rc != 0 && rc != EINTR)) {
            break;
        }
    }
    bool expired = !event->completed;
    pthread_mutex_unlock(&event->mutex);
    if (expired) {
        event->uc->timed_out = true;
        uc_emu_stop(event->uc);
    }
    return NULL;
}
static bool qqtjs_timeout_begin(uc_engine *uc,
                                struct qqtjs_timeout_event *event,
                                uint64_t nanoseconds)
{
    // Large/unusual timeouts retain the upstream implementation unchanged.
    if (nanoseconds > 3600ULL * 1000000000ULL ||
        clock_gettime(CLOCK_MONOTONIC, &event->deadline) != 0) {
        return false;
    }
    if (pthread_mutex_init(&event->mutex, NULL) != 0) {
        return false;
    }
    pthread_condattr_t attributes;
    if (pthread_condattr_init(&attributes) != 0) {
        pthread_mutex_destroy(&event->mutex);
        return false;
    }
    if (pthread_condattr_setclock(&attributes, CLOCK_MONOTONIC) != 0) {
        pthread_condattr_destroy(&attributes);
        pthread_mutex_destroy(&event->mutex);
        return false;
    }
    int rc = pthread_cond_init(&event->condition, &attributes);
    pthread_condattr_destroy(&attributes);
    if (rc != 0) {
        pthread_mutex_destroy(&event->mutex);
        return false;
    }
    uc->timeout = nanoseconds;
    event->uc = uc;
    event->completed = false;
    event->deadline.tv_sec += nanoseconds / 1000000000ULL;
    event->deadline.tv_nsec += nanoseconds % 1000000000ULL;
    if (event->deadline.tv_nsec >= 1000000000L) {
        event->deadline.tv_sec++;
        event->deadline.tv_nsec -= 1000000000L;
    }
    rc = qemu_thread_create(uc, &event->thread, "timeout-event",
                            qqtjs_timeout_wait, event, QEMU_THREAD_JOINABLE);
    if (rc != 0) {
        pthread_cond_destroy(&event->condition);
        pthread_mutex_destroy(&event->mutex);
        return false;
    }
    return true;
}
static void qqtjs_timeout_finish(struct qqtjs_timeout_event *event)
{
    pthread_mutex_lock(&event->mutex);
    event->completed = true;
    pthread_cond_signal(&event->condition);
    pthread_mutex_unlock(&event->mutex);
    qemu_thread_join(&event->thread);
    pthread_cond_destroy(&event->condition);
    pthread_mutex_destroy(&event->mutex);
}
#endif
