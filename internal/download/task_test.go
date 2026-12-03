package download

import (
	"net/http"
	"os"
	"testing"
)

// A task is queued before any server has answered, so it has no file name
// yet; the row still has to say what it is. The name it lands under wins once
// there is one, and until then the URL decides.
func TestDisplayNameFallsBackToTheURL(t *testing.T) {
	cases := []struct {
		name string
		task Task
		want string
	}{
		{
			name: "the file name wins",
			task: Task{URL: "https://example.com/a/other.iso", FileName: "real.iso"},
			want: "real.iso",
		},
		{
			name: "a url that names a file",
			task: Task{URL: "https://cdn.example.com/model/1711276/krea2.QZ.safetensors?X-Amz-Expires=86400"},
			want: "krea2.QZ.safetensors",
		},
		{
			name: "a media extension with digits",
			task: Task{URL: "https://cdn.example.com/v/movie.mp4?token=x"},
			want: "movie.mp4",
		},
		{
			name: "a page url keeps its site",
			task: Task{URL: "https://github.com/ateymoori/oh-my-android/releases/tag/v0.4.7"},
			want: "github.com/v0.4.7",
		},
		{
			name: "an escaped newline stays one line",
			task: Task{URL: "https://example.com/a%0Ab"},
			want: "example.com/ab",
		},
		{
			name: "no path at all",
			task: Task{URL: "https://www.huggingface.co/"},
			want: "huggingface.co",
		},
		{
			name: "nothing to go on",
			task: Task{URL: "::not a url::"},
			want: "download",
		},
	}
	for _, c := range cases {
		if got := c.task.DisplayName(); got != c.want {
			t.Errorf("%s: DisplayName() = %q, want %q", c.name, got, c.want)
		}
	}
}

// Removing a task that never started must not touch the download folder: the
// path of a task without a file name is the folder itself.
func TestRemoveKeepsTheFolderOfATaskThatNeverStarted(t *testing.T) {
	dir := t.TempDir()
	m := New(&http.Client{}, Config{Dir: dir}, nil)
	t.Cleanup(m.Close)

	m.mu.Lock()
	m.tasks["never"] = &Task{ID: "never", URL: "https://example.com/page", Dir: dir, Status: StatusPaused, Size: -1}
	m.order = []string{"never"}
	m.mu.Unlock()

	m.Remove("never", true)

	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("download folder removed with the task: %v", err)
	}
}
