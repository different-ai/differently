package org.differently.gallery;

import android.app.Activity;
import android.graphics.Color;
import android.os.Bundle;
import android.view.Gravity;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;

public final class SampleActivity extends Activity {
    private int taps;

    @Override
    public void onCreate(Bundle state) {
        super.onCreate(state);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        content.setGravity(Gravity.CENTER);
        content.setBackgroundColor(Color.rgb(21, 42, 40));

        TextView title = new TextView(this);
        title.setText("Sandbox sample app");
        title.setTextSize(26);
        title.setTextColor(Color.WHITE);
        content.addView(title);

        Button button = new Button(this);
        button.setText("Count taps");
        content.addView(button);

        TextView count = new TextView(this);
        count.setText("Taps: 0");
        count.setTextSize(20);
        count.setTextColor(Color.WHITE);
        content.addView(count);

        button.setOnClickListener(view -> count.setText("Taps: " + ++taps));
        setContentView(content);
    }
}
