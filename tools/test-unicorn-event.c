// Standalone Linux watchdog correctness probe, no business data.
#include <stdint.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <unistd.h>
#include <pthread.h>
#if defined(__linux__)
typedef struct { pthread_t thread; } QemuThread;
typedef struct { uint64_t timeout; bool timed_out; bool stopped; } uc_engine;
#define QEMU_THREAD_JOINABLE 0
static int qemu_thread_create(uc_engine *uc,QemuThread *t,const char *n,void *(*run)(void *),void *a,int mode){(void)uc;(void)n;(void)mode;return pthread_create(&t->thread,NULL,run,a);}
static void *qemu_thread_join(QemuThread *t){void *r=NULL;pthread_join(t->thread,&r);return r;}
static void uc_emu_stop(uc_engine *uc){__atomic_store_n(&uc->stopped,true,__ATOMIC_RELEASE);}
#include "unicorn-event-timer.c.inc"
static double clock_ms(void){struct timespec t;clock_gettime(CLOCK_MONOTONIC,&t);return t.tv_sec*1000.0+t.tv_nsec/1e6;}
int main(void){
 for(int i=0;i<200;i++){
  uc_engine uc={0};struct qqtjs_timeout_event event;double start=clock_ms();
  if(!qqtjs_timeout_begin(&uc,&event,5000000000ULL))return 2;
  qqtjs_timeout_finish(&event);
  if(__atomic_load_n(&uc.stopped,__ATOMIC_ACQUIRE)||uc.timed_out||uc.timeout!=5000000000ULL||clock_ms()-start>1000)return 3;
 }
 uc_engine uc={0};struct qqtjs_timeout_event event;double start=clock_ms();
 if(!qqtjs_timeout_begin(&uc,&event,10000000ULL))return 4;
 while(!__atomic_load_n(&uc.stopped,__ATOMIC_ACQUIRE)){if(clock_ms()-start>500)return 5;usleep(100);}
 double elapsed=clock_ms()-start;qqtjs_timeout_finish(&event);
 if(!uc.timed_out||elapsed<9)return 6;
 if(qqtjs_timeout_begin(&uc,&event,3601000000000ULL))return 7;
 printf("EVENT_TIMER_TEST early_completion=200 deadline_ms=10 observed_ms=%.3f timed_out=true huge_timeout_uses_upstream=true\n",elapsed);return 0;
}
#else
int main(void){puts("EVENT_TIMER_TEST Linux-only, not executed on this platform");return 77;}
#endif
