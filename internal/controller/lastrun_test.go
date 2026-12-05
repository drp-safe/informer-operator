package controller

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func job(name string, age time.Duration, cond batchv1.JobConditionType) batchv1.Job {
	j := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "demo",
		CreationTimestamp: metav1.NewTime(time.Now().Add(-age))}}
	if cond != "" {
		j.Status.Conditions = []batchv1.JobCondition{{Type: cond, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}
	}
	return j
}

func TestLastRunFromJobs(t *testing.T) {
	if c := lastRunFromJobs(nil, 1); c != nil {
		t.Errorf("aucun Job : %+v", c)
	}
	// Le plus récent l'emporte, même en échec après un succès.
	c := lastRunFromJobs([]batchv1.Job{job("ancien", 2*time.Hour, batchv1.JobComplete), job("recent", time.Minute, batchv1.JobFailed)}, 1)
	if c.Status != metav1.ConditionFalse || c.Reason != "Failed" || c.Message == "" {
		t.Errorf("échec récent : %+v", c)
	}
	c = lastRunFromJobs([]batchv1.Job{job("recent", time.Minute, batchv1.JobComplete), job("ancien", time.Hour, batchv1.JobFailed)}, 1)
	if c.Status != metav1.ConditionTrue || c.Reason != "Succeeded" {
		t.Errorf("succès récent : %+v", c)
	}
	c = lastRunFromJobs([]batchv1.Job{job("en-cours", time.Second, "")}, 1)
	if c.Status != metav1.ConditionUnknown || c.Reason != "Running" {
		t.Errorf("en cours : %+v", c)
	}
}
