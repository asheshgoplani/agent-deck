/*
 * agent-deck.com settings. Edit this file only; the page and script stay as they are.
 *
 * earlyAccessAction: THE ONE LINE that turns the early-access form on and picks the
 *   provider. It is the "action" URL of the provider's form, copied from its embed code.
 *   "" means the form is off and the page says "Sign-up opens soon".
 *   The script recognises the provider from the URL and names the fields for it:
 *     MailerLite (recommended): https://assets.mailerlite.com/jsonp/<account>/forms/<form>/subscribe
 *     Buttondown:               https://buttondown.com/api/emails/embed-subscribe/<username>
 *     Formspree:                https://formspree.io/f/<form-id>
 *     Your own endpoint:        any other https URL; fields keep their plain names
 *                               (email, name, company, role, use_case, harnesses, platform).
 *   Swapping providers is changing this one line.
 *
 * privacyReady: set to true once /privacy/ names the controller (website/README.md, "Going live").
 *   The form never shows while this is false.
 */
window.AGENT_DECK_SITE = {
  earlyAccessAction: "",
  privacyReady: false
};
