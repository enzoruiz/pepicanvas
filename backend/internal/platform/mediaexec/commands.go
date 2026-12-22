package mediaexec

// Command is a shell-free executable specification consumed by Runner.
type Command struct {
	Path string
	Args []string
	Env  []string
	Dir  string
}

func metadataCommand(config Config, dir, input string) Command {
	return command(config.FFprobePath, dir,
		"-hide_banner", "-v", "error", "-nostdin",
		"-protocol_whitelist", "file",
		// The sample aspect ratio, rotate tag and display matrix tell
		// whether a video displays as its decoded frames; the sample rate
		// and time base give an audio stream's samples their duration, and
		// the attached_pic disposition marks an MP3's cover art.
		"-show_entries", "format=format_name,duration:stream=codec_type,codec_name,width,height,duration,nb_frames,sample_aspect_ratio,sample_rate,time_base:stream_disposition=attached_pic:stream_tags=rotate:stream_side_data=side_data_type,rotation",
		"-of", "json", input,
	)
}

func frameCommand(config Config, dir, input string) Command {
	return command(config.FFprobePath, dir,
		"-hide_banner", "-v", "error", "-nostdin",
		"-protocol_whitelist", "file",
		"-select_streams", "v:0", "-show_frames",
		// ffprobe always lists frame side data, such as the x264 SEI
		// message; the empty selection drops every entry of it.
		"-show_entries", "frame=width,height:frame_side_data=",
		"-of", "json", input,
	)
}

// sampleCommand decodes every audio frame and lists its duration and samples,
// one compact JSON line per frame.
func sampleCommand(config Config, dir, input string) Command {
	return command(config.FFprobePath, dir,
		"-hide_banner", "-v", "error", "-nostdin",
		"-protocol_whitelist", "file",
		"-select_streams", "a:0", "-show_frames",
		"-show_entries", "frame=duration,nb_samples:frame_side_data=",
		"-of", "json=c=1", input,
	)
}

func decodeCommand(config Config, dir, input string) Command {
	return command(config.FFmpegPath, dir,
		"-hide_banner", "-v", "error", "-xerror", "-nostdin",
		"-protocol_whitelist", "file", "-err_detect", "explode",
		"-i", input,
		"-map", "0:v?", "-map", "0:a?", "-sn", "-dn",
		"-f", "null", "-",
	)
}

// audioDecodeCommand decodes only the audio stream, so an MP3's cover art
// is never decoded (US-014 L8).
func audioDecodeCommand(config Config, dir, input string) Command {
	return command(config.FFmpegPath, dir,
		"-hide_banner", "-v", "error", "-xerror", "-nostdin",
		"-protocol_whitelist", "file", "-err_detect", "explode",
		"-i", input,
		"-map", "0:a:0", "-sn", "-dn",
		"-f", "null", "-",
	)
}

func command(path, dir string, args ...string) Command {
	return Command{
		Path: path,
		Args: args,
		Env:  []string{"HOME=" + dir, "LANG=C", "LC_ALL=C", "TMPDIR=" + dir},
		Dir:  dir,
	}
}
